package proxyx

// probe.go — чекер эндпоинтов WARP и автоподбор рабочего.
//
// Зачем: адреса 162.159.19x.x не равнозначны. В одной и той же сети один
// адрес молча теряет пакеты после ClientHello (блокировка по IP у провайдера),
// другой отвечает TLS, но отвергает клиентский сертификат на CONNECT-IP
// (`tls: unknown certificate`), третий работает. Проверено на живом канале:
// 162.159.198.2 — тишина, 162.159.197.2 — отказ на CONNECT-IP,
// 162.159.198.3 — рабочий туннель за ~1 с.
//
// Поэтому при старте перебираем весь пул сразу, а не по очереди: полный
// CONNECT-IP на каждом кандидате, замер RTT, живые — в начало списка. Дальше
// работает штатный механизм штрафов (masque.go): если подобранный эндпоинт
// умрёт, перебор пойдёт по остальным, а чекер можно позвать повторно.
//
// Если ни один адрес не прошёл без вмешательства, а с дроблением ClientHello
// (dpi.go) проходит — включаем обход автоматически и пишем об этом в лог.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yosida95/uritemplate/v3"
)

// Параметры чекера.
const (
	// probeTimeout — сколько ждём один кандидат. Живой адрес отвечает за
	// 130–250 мс, а заблокированный по IP молчит до таймаута чтения, поэтому
	// значение держим компромиссным: 3 с хватает на медленный RTT и не
	// затягивает старт демона, который ждёт результаты всех кандидатов.
	probeTimeout = 3 * time.Second
	// probeParallel — сколько кандидатов проверяем одновременно. Больше не
	// нужно: пул небольшой, а на телефоне каждый сокет стоит памяти.
	probeParallel = 6
)

// warpPoolV4 — адреса MASQUE-эндпоинтов Cloudflare (один anycast-пул WARP),
// которые проверены живьём на этом канале. Замеры (RTT до CONNECT-IP):
//
//	162.159.198.3 — ok 174 мс
//	162.159.198.4 — ok 139 мс
//	162.159.198.5 — ok 145 мс
//	162.159.198.6 — ok 178 мс
//
// Сознательно не включены, чтобы не платить таймаутом на каждом старте:
//
//	162.159.198.1, 197.1, 197.3, 197.4 — TLS есть, но публичный ключ
//	    эндпоинта не совпадает с пином аккаунта (другая нода);
//	162.159.197.2, 197.5, 197.6 — TLS есть, но CONNECT-IP отвергает
//	    клиентский сертификат (`tls: unknown certificate`);
//	162.159.198.2 — блокировка по IP: молчание до таймаута чтения
//	    (это адрес из аккаунта, он всё равно попадает в профили отдельно).
//
// Адрес из аккаунта здесь не дублируется: masqueProfiles добавляет его сам,
// а чекер отранжирует — живой встанет первым.
func warpPoolV4(*masqueAccount) []string {
	return []string{
		"162.159.198.3",
		"162.159.198.4",
		"162.159.198.5",
		"162.159.198.6",
	}
}

// EndpointProbe — результат проверки одного кандидата.
type EndpointProbe struct {
	Endpoint string        `json:"endpoint"`
	Proto    string        `json:"proto"`
	SNI      string        `json:"sni"`
	DPI      bool          `json:"dpi,omitempty"`
	RTT      time.Duration `json:"rtt_ns"`
	OK       bool          `json:"ok"`
	Error    string        `json:"error,omitempty"`
}

// String — строка для лога и вывода `pixie-warpp -probe`. Протокол и SNI
// печатаются обязательно: один и тот же адрес проверяется с несколькими
// именами, и без них строки неразличимы.
func (r EndpointProbe) String() string {
	tag := ""
	if r.DPI {
		tag = " [dpi]"
	}
	if r.OK {
		return fmt.Sprintf("%-3s %-22s %-30s ok   %6.0f мс%s",
			r.Proto, r.Endpoint, r.SNI, float64(r.RTT)/float64(time.Millisecond), tag)
	}
	return fmt.Sprintf("%-3s %-22s %-30s отказ %s%s",
		r.Proto, r.Endpoint, r.SNI, r.Error, tag)
}

// probeProfiles проверяет профили параллельно и возвращает результаты в
// исходном порядке. Каждый кандидат поднимает настоящий CONNECT-IP: только он
// отличает рабочий адрес от того, что отдаёт TLS, но отвергает клиента.
func (t *masqueTunnel) probeProfiles(ctx context.Context, ps []masqueProfile, dpi dpiConfig) []EndpointProbe {
	res := make([]EndpointProbe, len(ps))
	sem := make(chan struct{}, probeParallel)
	var wg sync.WaitGroup
	for i := range ps {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			p := ps[i]
			res[i] = EndpointProbe{Endpoint: p.Endpoint.String(), Proto: p.Proto, SNI: p.SNI, DPI: dpi.enabled()}
			pctx, cancel := context.WithTimeout(ctx, probeTimeout)
			defer cancel()
			start := time.Now()
			c, err := t.openProfileDPI(pctx, p, dpi)
			if err != nil {
				res[i].Error = err.Error()
				return
			}
			res[i].OK = true
			res[i].RTT = time.Since(start)
			c.close()
		}(i)
	}
	wg.Wait()
	return res
}

// rank ставит рабочие кандидаты в начало (по возрастанию RTT), отказы — после
// них в исходном порядке.
func rank(ps []masqueProfile, res []EndpointProbe) []masqueProfile {
	type item struct {
		p   masqueProfile
		rtt time.Duration
		ok  bool
	}
	items := make([]item, len(ps))
	for i := range ps {
		items[i] = item{p: ps[i], rtt: res[i].RTT, ok: res[i].OK}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].ok != items[j].ok {
			return items[i].ok
		}
		if items[i].ok && items[j].ok {
			return items[i].rtt < items[j].rtt
		}
		return false
	})
	out := make([]masqueProfile, len(items))
	for i, it := range items {
		out[i] = it.p
	}
	return out
}

// bootstrap один раз перебирает профили при старте и ставит рабочий первым.
//
// Проверяем только h2 с первым SNI: остальные комбинации — те же адреса с
// другим именем, они лишь удвоят время старта. h3 остаётся в общем списке:
// если UDP открыт, профили h3 просто пойдут после отранжированных h2.
//
// Порядок: сначала как есть; если ничего не поднялось и дробление ClientHello
// разрешено (не выключено явно) — второй проход с дроблением. Так «нужен ли
// обход DPI» определяется по факту, а не угадывается.
func (t *masqueTunnel) bootstrap() {
	if strings.EqualFold(strings.TrimSpace(t.cfg.Probe), "off") {
		return
	}
	t.mu.Lock()
	ps := append([]masqueProfile(nil), t.profiles...)
	t.mu.Unlock()
	if len(ps) == 0 {
		return
	}

	primary := ps[0].SNI
	var cands []masqueProfile
	var rest []masqueProfile
	for _, p := range ps {
		if p.Proto == "h2" && p.SNI == primary {
			cands = append(cands, p)
		} else {
			rest = append(rest, p)
		}
	}
	if len(cands) == 0 {
		return
	}

	res := t.probeProfiles(t.ctx, cands, t.dpi)
	alive := countOK(res)
	t.logProbe("чекер эндпоинтов", res, alive)

	if alive == 0 && !t.dpi.enabled() && !strings.EqualFold(t.cfg.DPI.Mode, "off") {
		d := dpiConfig{Mode: "split", Pieces: 2}
		t.logf("masque: без обхода DPI не поднялся ни один эндпоинт, пробую дробление ClientHello")
		res2 := t.probeProfiles(t.ctx, cands, d)
		if countOK(res2) > 0 {
			t.dpi = d
			res = res2
			alive = countOK(res)
			t.logf("masque: дробление ClientHello помогает, обход DPI включён автоматически")
			t.logProbe("чекер с обходом DPI", res, alive)
		}
	}

	if alive == 0 {
		t.logf("masque: ни один эндпоинт не ответил, оставляю штатный перебор")
		return
	}

	ranked := rank(cands, res)
	out := append(append([]masqueProfile(nil), ranked...), rest...)
	t.mu.Lock()
	t.profiles = out
	t.blocked = make([]time.Time, len(out))
	t.fails = make([]int, len(out))
	t.mu.Unlock()
	t.logf("masque: выбран %s (%.0f мс), профилей в переборе: %d",
		ranked[0].Endpoint, float64(res[bestIndex(res)].RTT)/float64(time.Millisecond), len(out))
}

func countOK(res []EndpointProbe) int {
	n := 0
	for _, r := range res {
		if r.OK {
			n++
		}
	}
	return n
}

func bestIndex(res []EndpointProbe) int {
	for i, r := range res {
		if r.OK {
			return i
		}
	}
	return 0
}

func (t *masqueTunnel) logProbe(title string, res []EndpointProbe, alive int) {
	t.logf("masque: %s: рабочих %d из %d", title, alive, len(res))
	for _, r := range res {
		t.logf("masque:   %s", r)
	}
}

// MasqueConfig — псевдоним настроек MASQUE для других пакетов (флаг -probe в
// cmd/pixie-warpp): сам тип внутренний, но поля у него экспортированы.
type MasqueConfig = masqueConfig

// ProbeWarp — публичная обёртка чекера для панели и флага -probe: поднимает
// клиентский TLS по аккаунту, перебирает пул и возвращает таблицу.
func ProbeWarp(mc MasqueConfig, logf func(string, ...any)) ([]EndpointProbe, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	acc, err := parseMasqueAccount(mc.Account)
	if err != nil {
		return nil, err
	}
	// Дефолт протокола (пусто = h2) выставляет masqueProfiles — здесь дублировать
	// его не нужно, иначе два места будут расходиться.
	profiles := masqueProfiles(mc, acc)
	if len(profiles) == 0 {
		return nil, errors.New("нет адресов для проверки")
	}
	t := &masqueTunnel{
		cfg: mc, acc: acc, logf: logf, tlsCache: make(map[string]*tls.Config),
		tmpl: uritemplate.MustNew(masqueConnectURI),
	}
	t.ctx, t.cancel = context.WithCancel(context.Background())
	defer t.cancel()

	dpi := mc.DPI.normalize()
	res := t.probeProfiles(t.ctx, profiles, dpi)
	if countOK(res) == 0 && !dpi.enabled() && !strings.EqualFold(mc.DPI.Mode, "off") {
		d := dpiConfig{Mode: "split", Pieces: 2}
		res = append(res, t.probeProfiles(t.ctx, profiles, d)...)
	}
	return res, nil
}

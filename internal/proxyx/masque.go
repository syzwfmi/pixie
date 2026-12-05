package proxyx

// masque.go — WARP через MASQUE (RFC 9484, CONNECT-IP): HTTP/2 поверх TLS на
// 443 (адрес из пула, см. probe.go), либо HTTP/3 поверх QUIC, если UDP/443 открыт.
//
// Зачем второй транспорт: провайдер режет UDP на все порты, кроме 53, поэтому
// WG-handshake до 2408 (и до 500/1701/4500/8443) не доходит. MASQUE по TCP/443
// проходит, но TSPU смотрит SNI `consumer-masque.cloudflareclient.com` и глушит
// поток после первого обмена (TLS-handshake и CONNECT-IP успевают, данные — нет).
// Лечится подменой SNI: провайдер видит безобидное имя, а сертификат мы, как и
// официальный клиент, не проверяем по имени — вместо этого пинним публичный
// ключ эндпоинта из аккаунта.
//
// Реализация CONNECT-IP и капсул — github.com/Diniboy1123/connect-ip-go (форк
// quic-go/connect-ip-go под не-RFC-совместимую реализацию Cloudflare).
// Схема подключения повторяет usque (MIT): TLS с клиентским сертификатом,
// CONNECT на https://cloudflareaccess.com, датаграммы — HTTP-капсулами.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	connectip "github.com/Diniboy1123/connect-ip-go"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/yosida95/uritemplate/v3"
	"golang.org/x/net/http2"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"pixie/internal/ca"
)

// ConnectURI — то, что Cloudflare ждёт в :path у CONNECT (так же у usque).
const masqueConnectURI = "https://cloudflareaccess.com"

// DefaultMasqueSNI — подмена SNI по умолчанию: любое безобидное имя Cloudflare.
// Сервер не маршрутизирует по SNI, ему важен клиентский сертификат.
const DefaultMasqueSNI = "www.cloudflare.com"

type masqueConfig struct {
	Account   string `json:"account,omitempty"`   // JSON аккаунта (формат usque)
	SNI       string `json:"sni,omitempty"`       // подменный SNI
	Protocol  string `json:"protocol,omitempty"`  // "h2" (по умолчанию) | "h3"
	Endpoint  string `json:"endpoint,omitempty"`  // ip:port, иначе из аккаунта
	MTU       int    `json:"mtu,omitempty"`       // 1280 по умолчанию
	Keepalive int    `json:"keepalive,omitempty"` // секунды, 0 = 30
	Insecure  bool   `json:"insecure,omitempty"`  // не пиннить ключ эндпоинта
	// DPI — обход разбора ClientHello (дробление по SNI). По умолчанию
	// выключен; включается автоматически, если чекер увидит, что без него не
	// проходит ни один эндпоинт.
	DPI dpiConfig `json:"dpi,omitempty"`
	// Probe — перебирать ли эндпоинты при старте: "" (да), "off" (нет).
	Probe string `json:"probe,omitempty"`
	// Tunnel — кто обрабатывает IP-пакеты туннеля: "netstack" (по умолчанию,
	// gvisor в userspace) или "utun" (интерфейс + ядерный TCP). На utun
	// действует только IPv4-адрес аккаунта.
	Tunnel string `json:"tunnel,omitempty"`
}

// masqueAccount — конфиг, который печатает `usque register` (или наш register).
type masqueAccount struct {
	PrivateKey     string `json:"private_key"`
	EndpointV4     string `json:"endpoint_v4"`
	EndpointV6     string `json:"endpoint_v6"`
	EndpointH2V4   string `json:"endpoint_h2_v4"`
	EndpointH2V6   string `json:"endpoint_h2_v6"`
	EndpointPubKey string `json:"endpoint_pub_key"`
	ID             string `json:"id"`
	AccessToken    string `json:"access_token"`
	IPv4           string `json:"ipv4"`
	IPv6           string `json:"ipv6"`
}

// MasqueAccount — экспортное имя masqueAccount: функции регистрации отдают его
// наружу (панель, cmd/pixie-register), а объявить переменную такого типа
// снаружи пакета без имени нельзя.
type MasqueAccount = masqueAccount

func parseMasqueAccount(s string) (*masqueAccount, error) {
	if strings.TrimSpace(s) == "" {
		return nil, errors.New("не задан аккаунт WARP (JSON)")
	}
	acc := &masqueAccount{}
	if err := json.Unmarshal([]byte(s), acc); err != nil {
		return nil, fmt.Errorf("аккаунт: %w", err)
	}
	if acc.PrivateKey == "" {
		return nil, errors.New("аккаунт: нет private_key")
	}
	if acc.EndpointPubKey == "" {
		return nil, errors.New("аккаунт: нет endpoint_pub_key")
	}
	if acc.IPv4 == "" && acc.IPv6 == "" {
		return nil, errors.New("аккаунт: нет ipv4/ipv6 (адрес внутри туннеля)")
	}
	return acc, nil
}

type masqueTunnel struct {
	cfg  masqueConfig
	acc  *masqueAccount
	dev  tun.Device
	utun *utunTunnel // не nil только в режиме "utun": нужен для сноса маршрутов
	*tunDialer
	logf   func(string, ...any)
	tmpl   *uritemplate.Template
	mtu    int
	keepal time.Duration
	// qkeep — интервал QUIC-keepalive. Отдельно от keepal: он должен быть
	// заметно меньше idle-таймаута, который объявляет Cloudflare.
	qkeep time.Duration
	// profiles — методы подключения к эндпоинту, которые перебираются по
	// порядку: транспорт (h3/h2), семейство (IPv6/IPv4), адрес и SNI. Первый,
	// через который реально прошёл пакет, и остаётся текущим.
	profiles []masqueProfile
	pi       int
	// blocked — до какого времени профиль отложен после неудачной попытки.
	// Без этого каждый переподключённый раз заново платили 8–12 с за
	// заведомо закрытый h3; с ним закрытый профиль пропускается, но
	// периодически всё равно проверяется.
	blocked []time.Time
	// fails — сколько раз подряд профиль не поднялся: штраф растёт
	// экспоненциально, иначе заблокированный наглухо эндпоинт продолжал бы
	// стоить по 12 с каждые несколько минут.
	fails []int
	// dpi — активные настройки обхода разбора ClientHello. Заполняются один
	// раз в bootstrap (до запуска перебора), поэтому читаются без блокировки.
	dpi dpiConfig

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu         sync.Mutex
	cur        *masqueConn
	curProfile masqueProfile
	curIdx     int
	tlsCache   map[string]*tls.Config
	since      time.Time
	lastErr    error
	attempts   int
	lastOK     time.Time

	rx, tx atomic.Int64
}

// masqueProfile — один способ достучаться до MASQUE-эндпоинта.
type masqueProfile struct {
	Proto    string   // "h3" | "h2"
	Endpoint net.Addr // *net.UDPAddr для h3, *net.TCPAddr для h2
	SNI      string
}

func (p masqueProfile) String() string {
	fam := "ipv4"
	if a, ok := p.Endpoint.(*net.UDPAddr); ok && a.IP.To4() == nil {
		fam = "ipv6"
	}
	if a, ok := p.Endpoint.(*net.TCPAddr); ok && a.IP.To4() == nil {
		fam = "ipv6"
	}
	ep := ""
	if p.Endpoint != nil {
		ep = p.Endpoint.String()
	}
	return p.Proto + "/" + fam + " " + ep
}

func (p masqueProfile) key() string {
	return p.Proto + "|" + p.Endpoint.String() + "|" + p.SNI
}

// masqueConn — одно живое MASQUE-соединение и всё, что нужно его закрыть.
//
// body — тело ответа CONNECT на HTTP/2: именно из него connect-ip-go читает
// датаграммы, поэтому закрывать его раньше времени нельзя (закрытие рвёт
// туннель сразу после handshake).
type masqueConn struct {
	conn   *connectip.Conn
	errs   chan error
	udp    *net.UDPConn
	tr     *http3.Transport
	trH2   *http2.Transport
	body   io.Closer
	cancel context.CancelFunc
}

func (c *masqueConn) close() {
	if c == nil {
		return
	}
	if c.conn != nil {
		_ = c.conn.Close()
	}
	if c.body != nil {
		_ = c.body.Close()
	}
	if c.cancel != nil {
		c.cancel()
	}
	if c.trH2 != nil {
		c.trH2.CloseIdleConnections()
	}
	if c.tr != nil {
		_ = c.tr.Close()
	}
	if c.udp != nil {
		_ = c.udp.Close()
	}
}

func newMasqueTunnel(cfg warpConfig, logf func(string, ...any)) (*masqueTunnel, error) {
	mc := cfg.Masque
	acc, err := parseMasqueAccount(mc.Account)
	if err != nil {
		return nil, fmt.Errorf("masque: %w", err)
	}

	profiles := masqueProfiles(mc, acc)
	if len(profiles) == 0 {
		return nil, errors.New("masque: в аккаунте нет ни одного эндпоинта (endpoint_v4/endpoint_v6/endpoint_h2_*)")
	}

	mtu := mc.MTU
	if mtu <= 0 {
		mtu = cfg.MTU
	}
	if mtu <= 0 {
		mtu = 1280
	}
	if mtu > 1500 {
		mtu = 1500
	}
	keepal := time.Duration(mc.Keepalive) * time.Second
	if keepal <= 0 {
		keepal = 30 * time.Second
	}
	// quic-go шлёт PING не чаще keepal, а Cloudflare объявляет свой idle-таймаут
	// (обычно 30 с). При keepal=30 PING приходит ровно на границе, и соединение
	// периодически умирает с «no recent network activity». Держим keepalive
	// заметно короче: треть от настроенного, но не больше 10 с.
	qkeep := keepal / 3
	if qkeep > 10*time.Second {
		qkeep = 10 * time.Second
	}
	if qkeep < 5*time.Second {
		qkeep = 5 * time.Second
	}

	// Ранняя проверка ключей аккаунта: лучше упасть на старте с внятной
	// ошибкой, чем молча перебирать профили с негодным сертификатом.
	if _, _, _, err := masqueTLS(acc, profiles[0].SNI, profiles[0].Proto == "h2", mc.Insecure); err != nil {
		return nil, err
	}

	var addrs []netip.Addr
	for _, s := range []string{acc.IPv4, acc.IPv6} {
		if s == "" {
			continue
		}
		if a, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil {
			addrs = append(addrs, a)
		}
	}
	if len(addrs) == 0 {
		return nil, errors.New("masque: в аккаунте нет валидных ipv4/ipv6")
	}
	dns := []netip.Addr{netip.MustParseAddr("1.1.1.1")}

	// Режим utun: пакеты уходят в ядро, TCP термирует iOS. Если интерфейс,
	// адрес или маршруты не поднялись — остаёмся на прежнем netstack, чтобы
	// не оставить прокси без выхода.
	var dev tun.Device
	var tnet *netstack.Net
	var utun *utunTunnel
	dial := func() *tunDialer { return newTunDialer("warp", tnet, dns) }
	if strings.EqualFold(strings.TrimSpace(mc.Tunnel), "utun") {
		var addr4 netip.Addr
		for _, a := range addrs {
			if a.Unmap().Is4() {
				addr4 = a.Unmap()
				break
			}
		}
		u, uerr := openUtun(mtu, addr4)
		if uerr != nil {
			logf("masque: utun не поднялся (%v), откат на netstack", uerr)
		} else {
			utun = u
			dev = u.Device()
			dial = func() *tunDialer { return newUtunDialer("warp", u, dns) }
			logf("masque: режим utun, интерфейс %s (index %d), адрес %s/32", u.Name(), u.Index(), addr4)
		}
	}
	if dev == nil {
		var err error
		dev, tnet, err = netstack.CreateNetTUN(addrs, dns, mtu)
		if err != nil {
			return nil, fmt.Errorf("masque netstack: %w", err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	t := &masqueTunnel{
		cfg: mc, acc: acc, dev: dev, utun: utun,
		tunDialer: dial(), logf: logf,
		tmpl: uritemplate.MustNew(masqueConnectURI), mtu: mtu,
		keepal: keepal, qkeep: qkeep, profiles: profiles, ctx: ctx, cancel: cancel,
		done: make(chan struct{}), tlsCache: make(map[string]*tls.Config),
		blocked: make([]time.Time, len(profiles)),
		fails:   make([]int, len(profiles)),
		dpi:     mc.DPI.normalize(),
	}

	go t.deviceReader()
	go t.run()

	names := make([]string, len(profiles))
	for i, p := range profiles {
		names[i] = p.String()
	}
	t.logf("masque: старт, профили=[%s], addrs=%v mtu=%d",
		strings.Join(names, "; "), addrs, mtu)
	return t, nil
}

// masqueAddr разбирает "host[:port]" в UDP- (h3) или TCP-адрес (h2).
func masqueAddr(addr string, h2 bool) (net.Addr, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, errors.New("пустой адрес")
	}
	host, portStr, err := net.SplitHostPort(addr)
	port := 443
	if err != nil {
		host, portStr = strings.Trim(addr, "[]"), ""
	}
	if portStr != "" {
		n, err := net.LookupPort("tcp", portStr)
		if err != nil {
			return nil, fmt.Errorf("порт %q: %w", portStr, err)
		}
		port = n
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		found, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("%s не резолвится: %w", host, err)
		}
		for _, a := range found {
			if a.IP.To4() != nil {
				ip = a.IP
				break
			}
		}
		if ip == nil && len(found) > 0 {
			ip = found[0].IP
		}
	}
	if ip == nil {
		return nil, fmt.Errorf("не удалось разобрать адрес %q", addr)
	}
	if h2 {
		return &net.TCPAddr{IP: ip, Port: port}, nil
	}
	return &net.UDPAddr{IP: ip, Port: port}, nil
}

// masqueProfiles собирает методы подключения в порядке приоритета.
//
// Сеть, в которой стоит телефон, решает, какой из них пройдёт: у российских
// провайдеров TCP/443 до Cloudflare режется по SNI, а UDP/443 по IPv4 — нет;
// в других сетях открыт только TCP. Поэтому «рабочий профиль» не задаётся
// конфигом, а находится перебором: сначала h2 (дефолт — он проходит там, где
// UDP режут), причём по всему пулу адресов, потом h3/IPv6 и h3/IPv4. Явно
// заданный endpoint ставится в начало — но только как первый кандидат, а не
// единственный.
func masqueProfiles(mc masqueConfig, acc *masqueAccount) []masqueProfile {
	proto := strings.ToLower(strings.TrimSpace(mc.Protocol))
	if proto == "" {
		// Документированный дефолт — h2: MASQUE по TCP/443 проходит там, где
		// UDP режут. Пустое поле не должно молча переключать на h3, иначе
		// пул запасных адресов (он собирается только для h2) не попадёт в
		// профили, и чекеру будет нечего перебирать.
		proto = "h2"
	}

	snis := []string{strings.TrimSpace(mc.SNI)}
	if snis[0] == "" {
		snis[0] = DefaultMasqueSNI
	}
	if snis[0] != DefaultMasqueSNI {
		// Заданный SNI может быть заблокирован сильнее дефолтного: пробуем оба.
		snis = append(snis, DefaultMasqueSNI)
	}

	type cand struct{ proto, addr string }
	pick := func(h string) string { return strings.TrimSpace(h) }
	h3v4, h3v6 := pick(acc.EndpointV4), pick(acc.EndpointV6)
	h2v4, h2v6 := pick(acc.EndpointH2V4), pick(acc.EndpointH2V6)
	// В аккаунтах usque h2-эндпоинт часто не заполнен, но это тот же адрес.
	if h2v4 == "" {
		h2v4 = h3v4
	}
	if h3v4 == "" && h2v4 != "" {
		h3v4 = h2v4
	}
	if h2v6 == "" {
		h2v6 = h3v6
	}

	var order []cand
	add := func(p, a string) {
		if a != "" {
			order = append(order, cand{p, a})
		}
	}
	if proto == "h2" {
		add("h2", h2v4)
		add("h2", h2v6)
		add("h3", h3v6)
		add("h3", h3v4)
		// Запасные адреса пула: в одной сети адрес из аккаунта может быть
		// заблокирован по IP, пока соседние в том же пуле работают.
		for _, a := range warpPoolV4(acc) {
			add("h2", a)
		}
	} else {
		add("h3", h3v6)
		add("h3", h3v4)
		add("h2", h2v4)
		add("h2", h2v6)
	}
	if ep := pick(mc.Endpoint); ep != "" {
		p := "h3"
		if proto == "h2" {
			p = "h2"
		}
		order = append([]cand{{p, ep}}, order...)
	}

	var out []masqueProfile
	seen := make(map[string]bool, len(order)*len(snis))
	for _, sni := range snis {
		for _, c := range order {
			a, err := masqueAddr(c.addr, c.proto == "h2")
			if err != nil {
				continue
			}
			p := masqueProfile{Proto: c.proto, Endpoint: a, SNI: sni}
			if seen[p.key()] {
				continue
			}
			seen[p.key()] = true
			out = append(out, p)
		}
	}
	return out
}

// profileTimeout — сколько ждать один профиль. h2 после установки TCP висит
// до таймаута чтения, поэтому ему даём меньше; h3 отвечает за десятки мс.
func profileTimeout(p masqueProfile) time.Duration {
	if p.Proto == "h2" {
		return 12 * time.Second
	}
	return 8 * time.Second
}

func (t *masqueTunnel) tlsFor(p masqueProfile) (*tls.Config, error) {
	t.mu.Lock()
	c, ok := t.tlsCache[p.key()]
	t.mu.Unlock()
	if ok {
		return c, nil
	}
	_, _, c, err := masqueTLS(t.acc, p.SNI, p.Proto == "h2", t.cfg.Insecure)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	t.tlsCache[p.key()] = c
	t.mu.Unlock()
	return c, nil
}

func (t *masqueTunnel) Close() {
	if t == nil {
		return
	}
	t.cancel()
	<-t.done
	if t.utun != nil {
		// Сначала снимаем ifscope-маршруты, потом закрываем интерфейс.
		t.utun.Close()
		return
	}
	_ = t.dev.Close()
}

func (t *masqueTunnel) Stats() tunnelStat {
	st := tunnelStat{State: "off"}
	st.Rx = t.rx.Load()
	st.Tx = t.tx.Load()
	t.mu.Lock()
	p, cur, since, lastErr := t.curProfile, t.cur, t.since, t.lastErr
	t.mu.Unlock()
	if p.Endpoint != nil {
		st.Endpoint = p.Endpoint.String()
		st.Method = p.String()
	}
	switch {
	case cur != nil:
		st.State = "tunnel"
		st.Since = since
	case lastErr != nil:
		st.State = "error"
		st.Error = lastErr.Error()
	default:
		st.State = "connecting"
	}
	return st
}

// Параметры ротации профилей.
const (
	// profilePenalty — сколько профиль не трогаем после неудачной попытки
	// поднять туннель. Не применяется к обрыву уже живого соединения: сон
	// iOS и смена сети не означают, что профиль плохой.
	profilePenalty = 3 * time.Minute
	// profilePenaltyMax — потолок штрафа при повторных неудачах подряд.
	profilePenaltyMax = 30 * time.Minute
	// upgradeAfter — через сколько на резервном профиле пробуем вернуться
	// на самый быстрый (первый в списке, h3/ipv6).
	upgradeAfter = 5 * time.Minute
	// healthEvery — период лёгкой пробы живости туннеля, healthSlow —
	// порог, после которого туннель считается деградировавшим. QUIC-путь
	// умеет тихо просесть до сотен КБ/с с RTT в секунды, и без пробы
	// процесс живёт с этим часами.
	healthEvery = 45 * time.Second
	healthSlow  = 3 * time.Second
)

// run держит туннель: connect → пока соединение живо, ждём; упало —
// переподключаемся с начала списка профилей, то есть сначала пробуем самый
// быстрый (h3/ipv6), и только потом спускаемся к h2.
//
// Раньше перебор начинался с последнего удачного профиля, поэтому после
// одного падения h3 процесс навсегда оставался на медленном h2/ipv6.
func (t *masqueTunnel) run() {
	defer close(t.done)
	t.bootstrap()
	for {
		if t.ctx.Err() != nil {
			return
		}
		c, err := t.connect()
		if err != nil {
			t.setErr(err)
			t.logf("masque: подключение не удалось: %v", err)
			if !sleepCtx(t.ctx, 3*time.Second) {
				return
			}
			continue
		}
		t.mu.Lock()
		p, idx := t.curProfile, t.curIdx
		t.cur, t.since, t.lastErr = c, time.Now(), nil
		t.attempts = 0
		t.mu.Unlock()
		t.logf("masque: туннель поднят через %s", p)

		var upgradeC <-chan time.Time
		var upgrade *time.Timer
		if target, ok := t.fastest(); ok && target != idx {
			upgrade = time.NewTimer(upgradeAfter)
			upgradeC = upgrade.C
			t.logf("masque: %s — резервный профиль, через %s проверю %s",
				p, upgradeAfter, t.profiles[target])
		}

		var lost error
		var planned bool
		health := time.NewTicker(healthEvery)
		slow := 0
	wait:
		for {
			select {
			case <-t.ctx.Done():
				if upgrade != nil {
					upgrade.Stop()
				}
				health.Stop()
				t.drop(c, nil)
				return
			case err := <-c.errs:
				lost = err
				break wait
			case <-health.C:
				d := t.probe()
				if d <= 0 || d > healthSlow {
					slow++
					t.logf("masque: проба туннеля медленная (%v, %d/2)", d, slow)
					if slow < 2 {
						continue wait
					}
					// Штраф не ставим: деградация лечится свежим соединением
					// на том же профиле, а штраф увёл бы перебор на мёртвые
					// эндпоинты. Порядок перебора и так пропускает закрытые.
					lost = fmt.Errorf("деградация: проба %v", d)
					t.logf("masque: туннель деградировал, переподключаюсь")
					break wait
				}
				slow = 0
			case <-upgradeC:
				// Активный поток не рвём: дождёмся паузы, иначе переключение
				// на h3 выглядит для клиента как обрыв загрузки.
				if t.busy(2 * time.Second) {
					t.logf("masque: проверка быстрого профиля отложена: идёт трафик")
					upgrade.Reset(upgradeAfter)
					continue wait
				}
				planned = true
				break wait
			}
		}
		health.Stop()
		if upgrade != nil {
			upgrade.Stop()
		}
		if planned {
			t.drop(c, nil)
			t.logf("masque: плановая проверка быстрого профиля (сейчас %s)", p)
		} else {
			// Обрыв живого соединения не считается отказом профиля.
			t.drop(c, lost)
		}
		if !sleepCtx(t.ctx, 2*time.Second) {
			return
		}
	}
}

// busy сообщает, идёт ли сейчас трафик через туннель: сравнивает счётчики
// за указанный интервал.
func (t *masqueTunnel) busy(d time.Duration) bool {
	before := t.rx.Load() + t.tx.Load()
	if !sleepCtx(t.ctx, d) {
		return false
	}
	return t.rx.Load()+t.tx.Load()-before > 64*1024
}

// probe измеряет, за сколько через туннель поднимается TCP до 1.1.1.1:443.
// 0 — не поднялся вовсе.
func (t *masqueTunnel) probe() time.Duration {
	ctx, cancel := context.WithTimeout(t.ctx, 6*time.Second)
	defer cancel()
	start := time.Now()
	conn, err := t.DialContext(ctx, "tcp", "1.1.1.1:443")
	if err != nil {
		return 0
	}
	d := time.Since(start)
	_ = conn.Close()
	return d
}

// Methods — упорядоченный список методов подключения (для панели и лога).
func (t *masqueTunnel) Methods() []string {
	out := make([]string, 0, len(t.profiles))
	for _, p := range t.profiles {
		out = append(out, p.String())
	}
	return out
}

// pickOrder возвращает порядок перебора: сначала профили без штрафа в штатном
// порядке (h3 раньше h2), затем отложенные — на случай, если больше ничего не
// поднимется.
func (t *masqueTunnel) pickOrder() (fresh, blocked []int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for i := range t.profiles {
		if t.blocked[i].After(now) {
			blocked = append(blocked, i)
		} else {
			fresh = append(fresh, i)
		}
	}
	return fresh, blocked
}

// fastest возвращает индекс самого быстрого профиля, который сейчас не под
// штрафом. Возвращаться к profiles[0] вслепую нельзя: если он закрыт в этой
// сети, каждая «плановая проверка» превращается в 8–12 с простоя.
func (t *masqueTunnel) fastest() (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for i := range t.profiles {
		if !t.blocked[i].After(now) {
			return i, true
		}
	}
	return 0, false
}

// penalize откладывает профиль, который не смог поднять туннель. Штраф
// удваивается с каждой неудачей подряд (до profilePenaltyMax): эндпоинт,
// закрытый наглухо, не должен стоить по 12 с на каждой попытке.
func (t *masqueTunnel) penalize(idx int) {
	d := profilePenalty
	t.mu.Lock()
	if idx < len(t.blocked) {
		if idx < len(t.fails) {
			t.fails[idx]++
			// shift ограничен 4: больше потолок всё равно не даст.
			shift := t.fails[idx] - 1
			if shift > 4 {
				shift = 4
			}
			if shift > 0 {
				d <<= shift
			}
		}
		if d > profilePenaltyMax {
			d = profilePenaltyMax
		}
		t.blocked[idx] = time.Now().Add(d)
	}
	p := t.profiles[idx]
	t.mu.Unlock()
	t.logf("masque: профиль %s отложен на %s после отказа", p, d.Round(time.Second))
}

// clearPenalty снимает штраф с рабочего профиля.
func (t *masqueTunnel) clearPenalty(idx int) {
	t.mu.Lock()
	if idx < len(t.blocked) {
		t.blocked[idx] = time.Time{}
	}
	if idx < len(t.fails) {
		t.fails[idx] = 0
	}
	t.mu.Unlock()
}

func (t *masqueTunnel) setErr(err error) {
	t.mu.Lock()
	t.lastErr = err
	t.mu.Unlock()
}

// drop помечает соединение мёртвым и закрывает его; повторный вызов безопасен.
func (t *masqueTunnel) drop(c *masqueConn, err error) {
	t.mu.Lock()
	if t.cur == c {
		t.cur = nil
		if err != nil {
			t.lastErr = err
		}
	}
	t.mu.Unlock()
	if err != nil {
		t.logf("masque: соединение потеряно: %v", err)
	}
	c.close()
}

// connect перебирает профили, пока какой-то не поднимется и не пропустит
// настоящий трафик. Проверка обязательна: бывает, что TLS и CONNECT-IP
// проходят, а датаграммы дальше не идут (так TSPU и режет h2).
//
// Перебор идёт в штатном порядке (h3/ipv6 → h3/ipv4 → h2/ipv4 → h2/ipv6),
// а не с последнего удачного профиля, иначе после падения h3 процесс
// залипал на медленном h2.
func (t *masqueTunnel) connect() (*masqueConn, error) {
	t.mu.Lock()
	n := len(t.profiles)
	t.mu.Unlock()
	if n == 0 {
		return nil, errors.New("masque: нет профилей подключения")
	}

	fresh, blocked := t.pickOrder()
	order := make([]int, 0, n)
	order = append(order, fresh...)
	order = append(order, blocked...)

	var lastErr error
	for i, idx := range order {
		p := t.profiles[idx]
		if i == len(fresh) && len(fresh) > 0 && len(blocked) > 0 {
			t.logf("masque: профили вне штрафа не подошли, пробую отложенные")
		}
		ctx, cancel := context.WithTimeout(t.ctx, profileTimeout(p))
		c, err := t.openProfile(ctx, p)
		cancel()
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", p, err)
			t.logf("masque: профиль %s не подошёл: %v", p, err)
			t.penalize(idx)
			continue
		}
		// Читать входящие нужно ДО проверки: проверка гоняет настоящий
		// TCP-коннект через netstack, и без читателя SYN-ACK некуда деть —
		// туннель выглядит живым, но трафик «не идёт» (rx=0).
		go t.connReader(c)
		if err := t.verify(c); err != nil {
			c.close()
			lastErr = fmt.Errorf("%s: %w", p, err)
			t.logf("masque: профиль %s поднялся, но трафик не идёт: %v", p, err)
			t.penalize(idx)
			continue
		}
		t.mu.Lock()
		t.pi = idx
		t.curProfile = p
		t.curIdx = idx
		t.mu.Unlock()
		t.clearPenalty(idx)
		return c, nil
	}
	if lastErr == nil {
		lastErr = errors.New("masque: все профили отклонены")
	}
	return nil, lastErr
}

// openProfile поднимает одно соединение выбранным методом.
func (t *masqueTunnel) openProfile(ctx context.Context, p masqueProfile) (*masqueConn, error) {
	return t.openProfileDPI(ctx, p, t.dpi)
}

// openProfileDPI — то же, но с явными настройками обхода DPI: чекеру нужно
// проверять кандидатов и с дроблением, и без него.
func (t *masqueTunnel) openProfileDPI(ctx context.Context, p masqueProfile, dpi dpiConfig) (*masqueConn, error) {
	tlsCfg, err := t.tlsFor(p)
	if err != nil {
		return nil, err
	}
	if p.Proto == "h2" {
		return t.dialH2(ctx, p, tlsCfg, dpi)
	}
	return t.dialH3(ctx, p, tlsCfg)
}

// verify прогоняет настоящий TCP-коннект через только что поднятый туннель.
func (t *masqueTunnel) verify(c *masqueConn) error {
	t.mu.Lock()
	t.cur = c
	t.mu.Unlock()

	ctx, cancel := context.WithTimeout(t.ctx, 10*time.Second)
	defer cancel()
	conn, err := t.DialContext(ctx, "tcp", "1.1.1.1:443")
	if err != nil {
		t.mu.Lock()
		if t.cur == c {
			t.cur = nil
		}
		t.mu.Unlock()
		return fmt.Errorf("проверка выхода: %w", err)
	}
	_ = conn.Close()
	t.mu.Lock()
	t.lastOK = time.Now()
	t.mu.Unlock()
	return nil
}

// dialH2 поднимает CONNECT-IP поверх TCP+TLS.
//
// Контекст запроса берётся от ctx туннеля, а не от короткого dial-таймаута:
// net/http рвёт запрос при отмене контекста, а для нас это означает мгновенную
// потерю только что поднятого туннеля. Таймаут на сам dial и CONNECT ставится
// дедлайном на TCP-соединении и снимается сразу после успеха.
func (t *masqueTunnel) dialH2(ctx context.Context, p masqueProfile, tlsCfg *tls.Config, dpi dpiConfig) (*masqueConn, error) {
	endpoint, ok := p.Endpoint.(*net.TCPAddr)
	if !ok {
		return nil, errors.New("masque: для http/2 нужен TCP-эндпоинт")
	}
	network := "tcp4"
	if endpoint.IP.To4() == nil {
		network = "tcp6"
	}
	deadline, _ := ctx.Deadline()

	var mu sync.Mutex
	var raw net.Conn
	tr := &http2.Transport{
		DialTLSContext: func(dctx context.Context, _, _ string, _ *tls.Config) (net.Conn, error) {
			d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
			c, err := d.DialContext(dctx, network, endpoint.String())
			if err != nil {
				return nil, err
			}
			if !deadline.IsZero() {
				_ = c.SetDeadline(deadline)
			}
			// Обход DPI применяется к первому Write, то есть к ClientHello.
			tc := tls.Client(wrapDPI(c, dpi), tlsCfg)
			if err := tc.HandshakeContext(dctx); err != nil {
				_ = c.Close()
				return nil, err
			}
			mu.Lock()
			raw = tc
			mu.Unlock()
			return tc, nil
		},
	}
	client := &http.Client{Transport: tr}

	h := http.Header{}
	h.Set("User-Agent", "")
	h.Set("cf-connect-proto", "cf-connect-ip")
	h.Set("pq-enabled", "false")

	reqCtx, reqCancel := context.WithCancel(t.ctx)
	ipConn, rsp, err := connectip.DialH2(reqCtx, client, t.tmpl, h)
	if err != nil {
		reqCancel()
		tr.CloseIdleConnections()
		// Соединение могло остаться открытым внутри транспорта — рвём его.
		mu.Lock()
		if raw != nil {
			_ = raw.Close()
		}
		mu.Unlock()
		return nil, err
	}
	mu.Lock()
	if raw != nil {
		_ = raw.SetDeadline(time.Time{})
	}
	mu.Unlock()
	c := &masqueConn{conn: ipConn, errs: make(chan error, 1), trH2: tr, cancel: reqCancel}
	if rsp != nil && rsp.Body != nil {
		c.body = rsp.Body
	}
	return c, nil
}

func (t *masqueTunnel) dialH3(ctx context.Context, p masqueProfile, tlsCfg *tls.Config) (*masqueConn, error) {
	endpoint, ok := p.Endpoint.(*net.UDPAddr)
	if !ok {
		return nil, errors.New("masque: для http/3 нужен UDP-эндпоинт")
	}
	// Семейство сокета должно совпадать с семейством адреса: udp4 не умеет
	// отправлять на IPv6, и QUIC молча висит до таймаута.
	network := "udp4"
	local := &net.UDPAddr{IP: net.IPv4zero}
	if endpoint.IP.To4() == nil {
		network = "udp6"
		local = &net.UDPAddr{IP: net.IPv6unspecified}
	}
	udpConn, err := net.ListenUDP(network, local)
	if err != nil {
		return nil, err
	}
	// ConnectionIDLength: без него бэкенд иногда отвечает PROTOCOL_VIOLATION.
	qtr := &quic.Transport{Conn: udpConn, ConnectionIDLength: 20}
	// KeepAlivePeriod заметно меньше idle-таймаута: при равных значениях PING
	// приходит ровно на границе, и соединение закрывается с «timeout: no
	// recent network activity».
	qconf := &quic.Config{
		EnableDatagrams: true,
		KeepAlivePeriod: t.qkeep,
		MaxIdleTimeout:  4 * t.qkeep,
		// PMTU-пробинг в этой сети вреден: как только quic-go поднимает
		// размер датаграммы выше реального MTU, крупные пакеты молча
		// теряются, скорость скачет 0.1–5 МБ/с, а CPU уходит в 50% на
		// ретрансмиссии. Держим безопасный 1252 байта.
		DisablePathMTUDiscovery: true,
	}
	conn, err := qtr.Dial(ctx, endpoint, tlsCfg, qconf)
	if err != nil {
		_ = udpConn.Close()
		return nil, err
	}
	tr := &http3.Transport{
		EnableDatagrams:    true,
		DisableCompression: true,
	}
	hconn := tr.NewClientConn(conn)

	h := http.Header{}
	h.Set("User-Agent", "")
	ipConn, rsp, err := connectip.Dial(ctx, hconn, t.tmpl, "cf-connect-ip", h, true)
	if err != nil {
		_ = tr.Close()
		_ = udpConn.Close()
		return nil, err
	}
	if rsp != nil {
		cs := conn.ConnectionState()
		t.logf("masque: %s CONNECT %s, датаграммы local=%v remote=%v",
			p, rsp.Status, cs.SupportsDatagrams.Local, cs.SupportsDatagrams.Remote)
	}
	c := &masqueConn{conn: ipConn, errs: make(chan error, 1), udp: udpConn, tr: tr}
	if rsp != nil && rsp.Body != nil {
		c.body = rsp.Body
	}
	return c, nil
}

// connReader читает пакеты из туннеля и отдаёт их в netstack.
func (t *masqueTunnel) connReader(c *masqueConn) {
	for {
		pkt, err := c.conn.ReadPacketZeroCopy(true)
		if err != nil {
			select {
			case c.errs <- err:
			default:
			}
			return
		}
		t.rx.Add(int64(len(pkt)))
		if _, err := t.dev.Write([][]byte{pkt}, 0); err != nil {
			select {
			case c.errs <- err:
			default:
			}
			return
		}
	}
}

// deviceReader — единственный читатель netstack: пакеты из SOCKS-сессий
// отправляются в текущее соединение. Отдельная горутина нужна потому, что
// dev.Read блокирующий, а переподключений за жизнь туннеля бывает много.
func (t *masqueTunnel) deviceReader() {
	buf := make([]byte, t.mtu+1) // +1 байт под context ID датаграммы
	sizes := make([]int, 1)
	bufs := make([][]byte, 1)
	for {
		bufs[0] = buf[1:]
		sizes[0] = 0
		if _, err := t.dev.Read(bufs, sizes, 0); err != nil {
			if t.ctx.Err() != nil {
				return
			}
			continue
		}
		n := sizes[0]
		if n <= 0 {
			continue
		}
		t.mu.Lock()
		c := t.cur
		t.mu.Unlock()
		if c == nil {
			continue
		}
		icmp, err := c.conn.WritePacketBuffer(buf, 1, n)
		if err != nil {
			t.logf("masque: отправка пакета (%d байт) не удалась: %v", n, err)
			select {
			case c.errs <- err:
			default:
			}
			continue
		}
		t.tx.Add(int64(n))
		if len(icmp) > 0 {
			_, _ = t.dev.Write([][]byte{icmp}, 0)
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// --- TLS ---

func masqueTLS(acc *masqueAccount, sni string, h2 bool, insecure bool) (*ecdsa.PrivateKey, *ecdsa.PublicKey, *tls.Config, error) {
	der, err := base64.StdEncoding.DecodeString(acc.PrivateKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("private_key не base64: %w", err)
	}
	priv, err := x509.ParseECPrivateKey(der)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("private_key: %w", err)
	}
	cert, err := masqueSelfSigned(priv)
	if err != nil {
		return nil, nil, nil, err
	}
	peer, err := masquePeerKey(acc.EndpointPubKey)
	if err != nil {
		return nil, nil, nil, err
	}

	next := "h2"
	if !h2 {
		next = "h3"
	}
	cfg := &tls.Config{
		Certificates: []tls.Certificate{{Certificate: cert, PrivateKey: priv}},
		ServerName:   sni,
		NextProtos:   []string{next},
		// РРјСЏ РІ СЃРµСЂС‚РёС„РёРєР°С‚Рµ Р·Р°РІРµРґРѕРјРѕ РЅРµ СЃРѕРІРїР°РґС‘С‚ СЃ РїРѕРґРјРµРЅРЅС‹Рј SNI.
		InsecureSkipVerify: true,
	}
	if !insecure {
		cfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("эндпоинт не прислал сертификат")
			}
			c, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return err
			}
			got, ok := c.PublicKey.(*ecdsa.PublicKey)
			if !ok {
				return x509.ErrUnsupportedAlgorithm
			}
			if !got.Equal(peer) {
				return errors.New("публичный ключ эндпоинта не совпадает с аккаунтом")
			}
			return nil
		}
	}
	return priv, peer, cfg, nil
}

func masqueSelfSigned(priv *ecdsa.PrivateKey) ([][]byte, error) {
	// Форма сертификата повторяет usque и официальный клиент: серийник 0,
	// пустой шаблон-родитель, сутки жизни. Cloudflare проверяет клиентский
	// сертификат по привязанному в аккаунте ключу и отвергает «самодельные»
	// варианты алертом `tls: unknown certificate`.
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(7 * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("сертификат клиента: %w", err)
	}
	return [][]byte{der}, nil
}

func masquePeerKey(pemText string) (*ecdsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(pemText)))
	if block == nil {
		return nil, errors.New("endpoint_pub_key: не PEM")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("endpoint_pub_key: %w", err)
	}
	ec, ok := pub.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("endpoint_pub_key: не ECDSA")
	}
	return ec, nil
}

// --- регистрация аккаунта ---

const (
	cfAPI        = "https://api.cloudflareclient.com"
	cfAPIVersion = "v0a4471"
)

type cfAccountData struct {
	ID     string `json:"id"`
	Token  string `json:"token"`
	Config struct {
		Peers []struct {
			PublicKey string `json:"public_key"`
			Endpoint  struct {
				V4 string `json:"v4"`
				V6 string `json:"v6"`
			} `json:"endpoint"`
		} `json:"peers"`
		Interface struct {
			Addresses struct {
				V4 string `json:"v4"`
				V6 string `json:"v6"`
			} `json:"addresses"`
		} `json:"interface"`
	} `json:"config"`
}

// RegisterMasqueAccount повторяет `usque register`: регистрирует устройство и
// РїСЂРёРІСЏР·С‹РІР°РµС‚ Рє РЅРµРјСѓ РЅР°С€ ECDSA-РєР»СЋС‡ РІ СЂРµР¶РёРјРµ MASQUE. РРґС‘С‚ РЅР°РїСЂСЏРјСѓСЋ, РїРѕСЌС‚РѕРјСѓ РЅР°
// iPhone бесполезен: провайдер режет api.cloudflareclient.com (см. Via).
func RegisterMasqueAccount(deviceName string) (*masqueAccount, error) {
	return registerMasque(cfHTTP, deviceName)
}

// RegisterMasqueAccountVia делает то же через локальный SOCKS5 (обычно
// 127.0.0.1:1081 — SSH-туннель). Зачем: с iPhone api.cloudflareclient.com
// недоступен — DNS отдаёт мусорные адреса, TCP висит до таймаута, — а через
// SSH-РІС‹С…РѕРґ СЂРµРіРёСЃС‚СЂР°С†РёСЏ РїСЂРѕС…РѕРґРёС‚. РРјСЏ С…РѕСЃС‚Р° СѓС…РѕРґРёС‚ РІ SOCKS5 РєР°Рє ATYP=3, С‚Р°Рє
// что резолвит его удалённая сторона, а не отравленный местный DNS.
func RegisterMasqueAccountVia(deviceName, socksAddr, user, pass string) (*masqueAccount, error) {
	if socksAddr == "" {
		return nil, errors.New("регистрация через прокси: пустой адрес SOCKS5")
	}
	tr := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: ca.Pool()},
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			c, _, err := socksConnect(socksAddr, user, pass, addr, 20*time.Second)
			if err != nil {
				return nil, err
			}
			// socksConnect ставит дедлайн на всю рукопожатую сессию; для
			// HTTP-запроса он не нужен и оборвал бы её на середине.
			_ = c.SetDeadline(time.Time{})
			return c, nil
		},
	}
	defer tr.CloseIdleConnections()
	return registerMasque(&http.Client{Timeout: 30 * time.Second, Transport: tr}, deviceName)
}

// RegisterWarpAccount — регистрация для панели: сначала через SSH-выход,
// потому что с iPhone прямой путь до api.cloudflareclient.com заблокирован
// провайдером, и только потом напрямую (Android, компьютер, SSH выключен).
// Второе значение — чем именно получилось, для лога панели.
func RegisterWarpAccount(deviceName string, ssh EgressConfig) (*masqueAccount, string, error) {
	if ssh.Enabled && ssh.Listen != "" {
		socks := loopbackAddr(ssh.Listen)
		a, err := RegisterMasqueAccountVia(deviceName, socks, ssh.User, ssh.Password)
		if err == nil {
			return a, "через SSH-туннель " + socks, nil
		}
		d, derr := RegisterMasqueAccount(deviceName)
		if derr == nil {
			return d, "напрямую (через SSH не вышло: " + err.Error() + ")", nil
		}
		return nil, "", fmt.Errorf("через SSH-туннель: %v; напрямую: %w", err, derr)
	}
	a, err := RegisterMasqueAccount(deviceName)
	return a, "напрямую", err
}

// loopbackAddr — адрес SOCKS5 в виде, по которому точно можно дозвониться из
// того же процесса. Listen у туннеля обычно 0.0.0.0:1081 («на всех
// интерфейсах»), и хотя connect на 0.0.0.0 местами работает, надёжнее явная
// петля: сам туннель всё равно локальный.
func loopbackAddr(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); host == "" || (ip != nil && ip.IsUnspecified()) {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return listen
}

// registerMasque — общая часть регистрации: клиент задаёт, как ходить в API.
//
// Схема повторяет usque и официальный клиент, и это важно: сначала POST с
// временным curve25519-ключом (создаётся аккаунт), затем PATCH, который
// привязывает наш ECDSA-ключ. В PATCH ключ уходит в DER/SPKI
// (`x509.MarshalPKIXPublicKey`), а не несжатым EC-поинтом: Cloudflare
// сравнивает клиентский сертификат именно с сохранённым SPKI, и при другом
// формате TLS-handshake проходит, но на CONNECT-IP приходит алерт
// `tls: unknown certificate` — проверено на живых аккаунтах обоих видов.
func registerMasque(client *http.Client, deviceName string) (*masqueAccount, error) {
	if deviceName == "" {
		deviceName = "pixie"
	}
	serial := make([]byte, 8)
	if _, err := rand.Read(serial); err != nil {
		return nil, err
	}
	wgPub := make([]byte, 32)
	if _, err := rand.Read(wgPub); err != nil {
		return nil, err
	}
	body := map[string]string{
		"key":           base64.StdEncoding.EncodeToString(wgPub),
		"install_id":    "",
		"fcm_token":     "",
		"tos":           time.Now().Format("2006-01-02T15:04:05.000-07:00"),
		"model":         "PC",
		"serial_number": hex.EncodeToString(serial),
		"os_version":    "",
		"key_type":      "curve25519",
		"tunnel_type":   "wireguard",
		"locale":        "en_US",
	}
	var reg cfAccountData
	if err := cfCall(client, http.MethodPost, cfAPI+"/"+cfAPIVersion+"/reg", "", body, &reg); err != nil {
		return nil, fmt.Errorf("регистрация WARP: %w", err)
	}
	if reg.ID == "" || reg.Token == "" {
		return nil, errors.New("регистрация WARP: пустой ответ API")
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	privDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, err
	}
	pubSPKI, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, err
	}

	var upd cfAccountData
	patch := map[string]string{
		"key":         base64.StdEncoding.EncodeToString(pubSPKI),
		"key_type":    "secp256r1",
		"tunnel_type": "masque",
		"name":        deviceName,
	}
	if err := cfCall(client, http.MethodPatch, cfAPI+"/"+cfAPIVersion+"/reg/"+reg.ID, reg.Token, patch, &upd); err != nil {
		return nil, fmt.Errorf("привязка ключа: %w", err)
	}
	if len(upd.Config.Peers) == 0 {
		return nil, errors.New("привязка ключа: в ответе нет peers")
	}
	return masqueAccountFrom(privDER, upd, reg.Token), nil
}

// masqueAccountFrom собирает аккаунт из ответа API.
func masqueAccountFrom(privDER []byte, reg cfAccountData, token string) *masqueAccount {
	peer := reg.Config.Peers[0]
	v4 := strings.TrimSuffix(peer.Endpoint.V4, ":0")
	return &masqueAccount{
		PrivateKey:     base64.StdEncoding.EncodeToString(privDER),
		EndpointV4:     v4,
		EndpointV6:     strings.TrimSuffix(strings.TrimPrefix(peer.Endpoint.V6, "["), "]:0"),
		EndpointH2V4:   v4,
		EndpointPubKey: peer.PublicKey,
		ID:             reg.ID,
		AccessToken:    token,
		IPv4:           reg.Config.Interface.Addresses.V4,
		IPv6:           reg.Config.Interface.Addresses.V6,
	}
}

// cfHTTP — клиент для API Cloudflare. Свой транспорт нужен ради корней TLS: на
// Android у Go нет системного бандла (см. internal/ca), и с дефолтным
// транспортом регистрация падала с «certificate signed by unknown authority»,
// хотя сети и HTTPS у приложений работали.
var cfHTTP = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		Proxy:             http.ProxyFromEnvironment,
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: ca.Pool()},
	},
}

func cfCall(client *http.Client, method, url, token string, body, out any) error {
	if client == nil {
		client = cfHTTP
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(method, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "WARP for Android")
	req.Header.Set("CF-Client-Version", "a-6.35-4471")
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s: %s", resp.Status, url, strings.TrimSpace(string(data)))
	}
	return json.Unmarshal(data, out)
}


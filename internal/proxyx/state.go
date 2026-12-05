package proxyx

// state.go — то, что видно снаружи процесса: файл конфига и снимок состояния.
//
// Прокси, панель и PXE — разные процессы (см. cmd/*), и у каждого выхода свой
// файл (см. tunnels.go). Общей памяти у них нет, поэтому общение идёт через
// файлы, и оба канала нужны были по отдельности:
//
//	etc/sshtun.json, etc/warpp.json — конфиг; панель пишет, процесс перечитывает
//	                  по mtime и применяет, перезапуская только свой листенер;
//	run/sshtun.json, run/warpp.json — снимок статуса; процесс пишет раз в пару
//	                  секунд, панель читает (и по возрасту понимает, что
//	                  процесс уже лежит).
//
// На Android оба выхода в одном процессе: etc/proxy.json и run/proxy.json.
//
// Никакого IPC-сокета и токенов между процессами не нужно: единственный
// писатель каждого файла — один процесс, запись атомарная (tmp + rename).

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"pixie/internal/ca"
)

// ReadConfig читает конфиг прокси. Отсутствующий файл — дефолт без ошибки.
func ReadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultConfig(), nil
		}
		return DefaultConfig(), err
	}
	cfg := DefaultConfig()
	if err := json.Unmarshal(b, &cfg); err != nil {
		return DefaultConfig(), fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// LoadConfig — ReadConfig для панели: битый или отсутствующий файл показывает
// как дефолт, чтобы форма в браузере не оставалась пустой.
func LoadConfig(path string) Config {
	cfg, _ := ReadConfig(path)
	return cfg
}

// MaskConfig вырезает секреты: панель и лог показывают, что пароль задан, но
// не пересылают его обратно в браузер и не пишут в открытом виде.
func MaskConfig(c Config) Config {
	c.SSH.Password = maskSecret(c.SSH.Password)
	c.SSH.SSH.Password = maskSecret(c.SSH.SSH.Password)
	if c.SSH.SSH.Key != "" {
		c.SSH.SSH.Key = maskSecret(c.SSH.SSH.Key)
	}
	c.WARP.Password = maskSecret(c.WARP.Password)
	c.WARP.WARP.Masque.Account = maskSecret(c.WARP.WARP.Masque.Account)
	return c
}

// WriteConfig пишет конфиг атомарно и только владельцу (там лежат пароли).
func WriteConfig(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// mergeSecrets переносит секреты из old в next, если в next они пустые или
// заменены маской: форма панели перерисовывается с «••••••», и сохранение без
// правки поля не должно затирать пароль.
func mergeSecrets(old, next Config) Config {
	keep := func(v, prev string) string {
		if v == "" || v == maskPlaceholder {
			return prev
		}
		return v
	}
	next.SSH.Password = keep(next.SSH.Password, old.SSH.Password)
	next.SSH.SSH.Password = keep(next.SSH.SSH.Password, old.SSH.SSH.Password)
	next.SSH.SSH.Key = keep(next.SSH.SSH.Key, old.SSH.SSH.Key)
	next.WARP.Password = keep(next.WARP.Password, old.WARP.Password)
	next.WARP.WARP.Masque.Account = keep(next.WARP.WARP.Masque.Account, old.WARP.WARP.Masque.Account)
	// Пустой user — авторизация выключена (socks.go включает её только при
	// непустом user). Пароль без логина не нужен, а «пусто = не менять» не
	// давало убрать креды из панели вовсе: поле показывало маску, очистить
	// его было нельзя. Поэтому чистим пару целиком.
	if strings.TrimSpace(next.SSH.User) == "" {
		next.SSH.Password = ""
	}
	if strings.TrimSpace(next.WARP.User) == "" {
		next.WARP.Password = ""
	}
	return next
}

// SaveConfig — сохранение конфига из панели, без доступа к живым листенерам.
// Секреты берутся из файла на диске: панель видела только маску.
func SaveConfig(path string, next Config) error {
	old, _ := ReadConfig(path)
	next = mergeSecrets(old, next)
	if err := validateConfig(next); err != nil {
		return err
	}
	return WriteConfig(path, next)
}

// ValidateConfig — экспортированная проверка для панели (та же, что у Manager).
func ValidateConfig(c Config) error { return validateConfig(c) }

// Snapshot — состояние туннелей на момент At. Пишет сам прокси-процесс.
type Snapshot struct {
	At      string   `json:"at"`
	PID     int      `json:"pid"`
	Proxies []Status `json:"proxies"`
}

// WriteSnapshot публикует снимок для панели (атомарно, читать может кто угодно).
func WriteSnapshot(path string, st []Status) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(Snapshot{
		At:      time.Now().Format(time.RFC3339Nano),
		PID:     os.Getpid(),
		Proxies: st,
	})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadSnapshot читает снимок и сообщает, насколько он старый: если процесс
// остановлен, файл остаётся на диске, и врать «туннель работает» нельзя.
func ReadSnapshot(path string) (Snapshot, time.Duration, error) {
	var snap Snapshot
	b, err := os.ReadFile(path)
	if err != nil {
		return snap, 0, err
	}
	if err := json.Unmarshal(b, &snap); err != nil {
		return snap, 0, err
	}
	age := time.Duration(0)
	if t, err := time.Parse(time.RFC3339Nano, snap.At); err == nil {
		age = time.Since(t)
	}
	return snap, age, nil
}

// Watch перечитывает конфиг, когда его изменил другой процесс (панель), и
// применяет правку теми же restartLocked, что и Save: живой WARP-туннель не
// рвётся из-за изменения SSH-секции.
func (m *Manager) Watch(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = 2 * time.Second
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	var lastMod time.Time
	var lastSize int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		st, err := os.Stat(m.path)
		if err != nil {
			continue
		}
		if st.ModTime().Equal(lastMod) && st.Size() == lastSize {
			continue
		}
		lastMod, lastSize = st.ModTime(), st.Size()

		// В flat-режиме файл содержит только свою секцию; readConfig
		// разбирает оба формата и возвращает дефолт вместо ошибки.
		cfg := m.readConfig()
		m.mu.Lock()
		changed := !sameConfig(cfg, m.cfg)
		m.mu.Unlock()
		if !changed {
			continue
		}
		m.logf("proxy: конфиг изменён извне, применяю")
		m.applyConfig(cfg)
	}
}

// sameConfig — сравнение через сериализацию: Config содержит срезы и указатели
// на вложенные структуры, обычное == для них не компилируется.
func sameConfig(a, b Config) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

// Probe прогоняет один CONNECT через SOCKS5-листенер по 127.0.0.1 — так панель
// проверяет туннель из своего процесса, не имея доступа к объектам прокси.
func Probe(listen, user, pass, target string, timeout time.Duration) (time.Duration, error) {
	c, started, err := socksConnect(listen, user, pass, target, timeout)
	if err != nil {
		return time.Since(started), err
	}
	_ = c.Close()
	return time.Since(started), nil
}

// Egress — результат проверки «выходит ли этот прокси в сеть». Панель
// показывает одну строку на прокси: OK, IP выхода и задержка либо ошибка.
type Egress struct {
	OK     bool   `json:"ok"`
	Target string `json:"target"`
	Ms     int64  `json:"ms"`
	At     string `json:"at,omitempty"`
	ExitIP string `json:"exit_ip,omitempty"`
	Error  string `json:"error,omitempty"`
}

// EgressTarget — маленький сервис, который просто отдаёт внешний IP.
const EgressTarget = "https://api.ipify.org"

// ProbeEgress делает настоящий HTTPS-запрос через SOCKS-листенер и возвращает
// IP, с которого запрос увидел интернет. Это и есть «путь выходит в сеть»:
// TCP-коннект может пройти, а данные по туннелю — нет.
//
// Первая попытка сразу после подъёма туннеля может попасть на прогревание
// DNS/NAT внутри MASQUE («read udp … i/o timeout»), поэтому при отказе
// повторяем один раз: иначе мониторинг минуту врёт «выхода нет».
func ProbeEgress(listen, user, pass string, timeout time.Duration) Egress {
	res := probeEgressOnce(listen, user, pass, timeout)
	if res.OK {
		return res
	}
	time.Sleep(1500 * time.Millisecond)
	return probeEgressOnce(listen, user, pass, timeout)
}

func probeEgressOnce(listen, user, pass string, timeout time.Duration) Egress {
	res := Egress{Target: EgressTarget}
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	started := time.Now()
	tr := &http.Transport{
		ForceAttemptHTTP2: true,
		DisableKeepAlives: true,
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			c, _, err := socksConnect(listen, user, pass, addr, timeout)
			return c, err
		},
		TLSClientConfig: &tls.Config{RootCAs: ca.Pool()},
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: timeout}
	req, err := http.NewRequest(http.MethodGet, EgressTarget, nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.Header.Set("User-Agent", "pixie")
	rsp, err := client.Do(req)
	res.Ms = time.Since(started).Milliseconds()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer func() { _ = rsp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(rsp.Body, 128))
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if rsp.StatusCode != http.StatusOK {
		res.Error = rsp.Status
		return res
	}
	ip := strings.TrimSpace(string(body))
	if net.ParseIP(ip) == nil {
		if len(ip) > 40 {
			ip = ip[:40]
		}
		res.Error = "неожиданный ответ: " + ip
		return res
	}
	res.OK = true
	res.ExitIP = ip
	return res
}

// socksConnect открывает TCP-соединение через SOCKS5-листенер и возвращает
// готовый к обмену net.Conn (CONNECT уже подтверждён).
func socksConnect(listen, user, pass, target string, timeout time.Duration) (net.Conn, time.Time, error) {
	if target == "" {
		target = "example.com:443"
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, time.Now(), fmt.Errorf("listen %q: %w", listen, err)
	}
	started := time.Now()
	d := &net.Dialer{Timeout: 10 * time.Second}
	c, err := d.Dial("tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		return nil, started, err
	}
	_ = c.SetDeadline(time.Now().Add(timeout))

	buf := make([]byte, 320)
	greet := []byte{5, 1, 0}
	if user != "" {
		greet = []byte{5, 2, 0, 2}
	}
	if _, err := c.Write(greet); err != nil {
		_ = c.Close()
		return nil, started, err
	}
	if _, err := io.ReadFull(c, buf[:2]); err != nil {
		_ = c.Close()
		return nil, started, err
	}
	if buf[0] != 5 {
		_ = c.Close()
		return nil, started, errors.New("ответ не SOCKS5")
	}
	switch buf[1] {
	case 0:
		// без авторизации
	case 2:
		if user == "" {
			_ = c.Close()
			return nil, started, errors.New("листенер требует логин/пароль")
		}
		if len(user) > 255 || len(pass) > 255 {
			_ = c.Close()
			return nil, started, errors.New("слишком длинный логин/пароль")
		}
		req := append([]byte{1, byte(len(user))}, user...)
		req = append(req, byte(len(pass)))
		req = append(req, pass...)
		if _, err := c.Write(req); err != nil {
			_ = c.Close()
			return nil, started, err
		}
		if _, err := io.ReadFull(c, buf[:2]); err != nil {
			_ = c.Close()
			return nil, started, err
		}
		if buf[1] != 0 {
			_ = c.Close()
			return nil, started, errors.New("SOCKS5: неверный логин или пароль")
		}
	default:
		_ = c.Close()
		return nil, started, errors.New("SOCKS5: метод авторизации не принят")
	}

	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		_ = c.Close()
		return nil, started, fmt.Errorf("target %q: %w", target, err)
	}
	req := []byte{5, 1, 0}
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			req = append(req, 1)
			req = append(req, ip4...)
		} else {
			req = append(req, 4)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			_ = c.Close()
			return nil, started, errors.New("слишком длинное имя")
		}
		req = append(req, 3, byte(len(host)))
		req = append(req, host...)
	}
	n, err := strconv.Atoi(portStr)
	if err != nil || n < 1 || n > 65535 {
		_ = c.Close()
		return nil, started, fmt.Errorf("target port %q", portStr)
	}
	req = append(req, byte(n>>8), byte(n))
	if _, err := c.Write(req); err != nil {
		_ = c.Close()
		return nil, started, err
	}
	hdr := make([]byte, 4)
	if _, err := io.ReadFull(c, hdr); err != nil {
		_ = c.Close()
		return nil, started, err
	}
	if hdr[0] != 5 {
		_ = c.Close()
		return nil, started, errors.New("ответ не SOCKS5")
	}
	if hdr[1] != 0 {
		_ = c.Close()
		return nil, started, fmt.Errorf("SOCKS5: %s", socksReplyText(hdr[1]))
	}
	// Дочитываем BND.ADDR/BND.PORT. Без этого их байты остаются в сокете и
	// попадают в следующий протокол: TLS видит мусор вместо ServerHello
	// («first record does not look like a TLS handshake»), хотя туннель жив.
	rest := 0
	switch hdr[3] {
	case 1: // IPv4
		rest = 4
	case 4: // IPv6
		rest = 16
	case 3: // домен: длина приходит отдельным байтом
		var n [1]byte
		if _, err := io.ReadFull(c, n[:]); err != nil {
			_ = c.Close()
			return nil, started, err
		}
		rest = int(n[0])
	default:
		_ = c.Close()
		return nil, started, fmt.Errorf("SOCKS5: тип адреса %d в ответе", hdr[3])
	}
	if _, err := io.ReadFull(c, make([]byte, rest+2)); err != nil {
		_ = c.Close()
		return nil, started, err
	}
	return c, started, nil
}

// socksReplyText — коды ответа CONNECT из RFC 1928.
func socksReplyText(code byte) string {
	switch code {
	case 1:
		return "общий сбой сервера"
	case 2:
		return "соединение запрещено правилами"
	case 3:
		return "сеть недоступна"
	case 4:
		return "хост недоступен"
	case 5:
		return "отказ в соединении"
	case 6:
		return "TTL истёк"
	case 7:
		return "команда не поддерживается"
	case 8:
		return "тип адреса не поддерживается"
	}
	return "код " + strconv.Itoa(int(code))
}

// Package portal — обратный SSH-туннель наружу.
//
// Телефон держит ИСХОДЯЩИЙ ssh-сеанс к публичному туннельному сервису
// (pinggy и совместимые) и просит remote-форварды TCP: публичный порт у
// провайдера -> локальный адрес (веб-vault, sshd, что угодно из конфига).
// Публичная ссылка приходит в баннере/версии сервера или в служебной
// сессии; сервис публикует её в файл и в снимок состояния, а ротация
// ссылки — периодическое переподключение.
//
// Требования, заложенные в дизайн:
//   - ssh НЕинтерактивный: BatchMode, только publickey, никаких паролей и
//     интерактивных шеллов — сеанс существует исключительно как транспорт
//     трафика (TCP-форварды), сессия открывается только на чтение вывода;
//   - endpoint выбирается полем via: "warp" (SOCKS5 127.0.0.1:1082),
//     "sshtun" (SOCKS5 127.0.0.1:1081), "direct" или "socks5://host:port".
//     Это те же выходы, что у панели; при сбоях Tailscale прямой путь часто
//     мёртв, и трафик уходит через выбранный туннель.
package portal

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Forward — один публикуемый TCP-порт: Local (host:port на телефоне) ->
// RemotePort у провайдера. RemotePort=0 — провайдер назначает сам (pinggy).
type Forward struct {
	Local      string `json:"local"`
	RemotePort int    `json:"remote_port,omitempty"`
}

// Config — etc/portal.json.
type Config struct {
	Enabled bool   `json:"enabled"`
	Host    string `json:"host"`           // a.pinggy.io
	Port    int    `json:"port"`           // 443
	User    string `json:"user,omitempty"` // логин провайдера; пусто — аноним
	// KeyFile — приватный ключ клиента. Обязателен: сервис не умеет пароли
	// и не должен уметь — неинтерактивный ssh только по ключу.
	KeyFile string `json:"key_file"`
	// HostKey — необязательный пин host key в формате "SHA256:..." (как
	// ssh-keyscan/ssh -o FingerprintHash=sha256). Пусто — ключ не проверяется:
	// pinggy отдаёт общий пул хостов и ключ там может меняться, поэтому пин
	// включается осознанно, когда провайдер его гарантирует.
	HostKey string `json:"host_key,omitempty"`
	// Via — warp | sshtun | direct | socks5://host:port.
	Via string `json:"via,omitempty"`
	// SocksUser/SocksPass — если выбранный SOCKS5 требует авторизацию.
	SocksUser string `json:"socks_user,omitempty"`
	SocksPass string `json:"socks_pass,omitempty"`
	// AuthListen/AuthUser/AuthPass — локальный SOCKS5 с паролем, который и
	// публикуется наружу. Нужен, чтобы внешний адрес не был открытым
	// прокси, а SSHTUN/WARP оставались без учётки для своих потребителей.
	// Слушает только петлю; forwards указывают на этот адрес.
	AuthListen string    `json:"auth_listen,omitempty"`
	AuthUser   string    `json:"auth_user,omitempty"`
	AuthPass   string    `json:"auth_pass,omitempty"`
	Forwards   []Forward `json:"forwards"`
	// RotateMinutes — как часто переподключаться ради новой ссылки (0 — 120).
	RotateMinutes int    `json:"rotate_minutes,omitempty"`
	URLFile       string `json:"url_file,omitempty"`
	// LinkListen/LinkPath/LinkPublicBase — отдельный петлевой листенер,
	// который отдаёт ТЕКУЩУЮ ссылку по секретному пути Funnel. Наружу его
	// публикует deploy/tailscale.sh; листенер слушает только петлю.
	// Пустые LinkListen и LinkPath — функция выключена.
	LinkListen     string `json:"link_listen,omitempty"`
	LinkPath       string `json:"link_path,omitempty"`
	LinkPublicBase string `json:"link_public_base,omitempty"`
}

// linkPathRe — секретный путь листенера: не короче 16 символов после «/»,
// без пробелов и кавычек, только буквы/цифры и безопасная пунктуация.
var linkPathRe = regexp.MustCompile(`^/[A-Za-z0-9/_.-]{15,127}$`)

// Validate проверяет конфиг; возвращает понятную ошибку для лога/панели.
func (c *Config) Validate() error {
	// Листенер ссылки проверяем и при выключенном туннеле: адрес и путь —
	// это отдельный вход в процесс, ошибка в них не должна ждать включения.
	if err := c.validateLink(); err != nil {
		return err
	}
	if !c.Enabled {
		return nil
	}
	if strings.TrimSpace(c.Host) == "" {
		return fmt.Errorf("portal: не задан host провайдера")
	}
	if c.Port <= 0 {
		c.Port = 22
	}
	if strings.TrimSpace(c.KeyFile) == "" {
		return fmt.Errorf("portal: key_file обязателен — ssh только по ключу, без пароля")
	}
	if len(c.Forwards) == 0 {
		return fmt.Errorf("portal: нет forwards — публиковать нечего")
	}
	if c.AuthListen != "" {
		host, _, err := net.SplitHostPort(c.AuthListen)
		if err != nil {
			return fmt.Errorf("portal: auth_listen %q: %w", c.AuthListen, err)
		}
		if host != "localhost" {
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				return fmt.Errorf("portal: auth_listen %s — только петля: наружу порт публикует провайдер", c.AuthListen)
			}
		}
		if strings.TrimSpace(c.AuthUser) == "" || c.AuthPass == "" {
			return fmt.Errorf("portal: auth_listen задан, но auth_user/auth_pass пусты — SOCKS5 без пароля наружу не публикуем")
		}
	}
	for i, f := range c.Forwards {
		if f.Local == "" {
			return fmt.Errorf("portal: forwards[%d]: пустой local", i)
		}
	}
	if c.RotateMinutes <= 0 {
		c.RotateMinutes = 120
	}
	return nil
}

// LinkURL — полный публичный адрес листенера, если задан link_public_base.
func (c *Config) LinkURL() string {
	if c.LinkPublicBase == "" || c.LinkPath == "" {
		return ""
	}
	return strings.TrimRight(c.LinkPublicBase, "/") + c.LinkPath
}

// validateLink — только поля листенера ссылки. Отдельно от Validate: битый
// конфиг туннеля (например, пустой key_file) не должен мешать листенеру
// подняться и честно отвечать 503.
func (c *Config) validateLink() error {
	if (c.LinkListen == "") != (c.LinkPath == "") {
		return fmt.Errorf("portal: link_listen и link_path задаются вместе")
	}
	if c.LinkListen != "" {
		host, _, err := net.SplitHostPort(c.LinkListen)
		if err != nil {
			return fmt.Errorf("portal: link_listen %q: %w", c.LinkListen, err)
		}
		if host != "localhost" {
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				return fmt.Errorf("portal: link_listen %s — только петля: наружу путь публикует Funnel", c.LinkListen)
			}
		}
		if !linkPathRe.MatchString(c.LinkPath) || strings.Contains(c.LinkPath, "..") ||
			strings.HasSuffix(c.LinkPath, "/") {
			return fmt.Errorf("portal: link_path %q — нужен /[A-Za-z0-9/_.-]{15,127} без «..» и хвостового «/»", c.LinkPath)
		}
	}
	if c.LinkPublicBase != "" {
		base := strings.TrimRight(c.LinkPublicBase, "/")
		if !strings.HasPrefix(base, "https://") && !strings.HasPrefix(base, "http://") {
			return fmt.Errorf("portal: link_public_base %q — ожидается http(s)://хост", c.LinkPublicBase)
		}
		c.LinkPublicBase = base
	}
	return nil
}

// ProxyAddr разворачивает via в адрес SOCKS5 и признак «напрямую».
// Адреса совпадают с конфигом панели: warp — :1082, sshtun — :1081.
func (c *Config) ProxyAddr() (addr string, direct bool, err error) {
	v := strings.ToLower(strings.TrimSpace(c.Via))
	switch v {
	case "", "direct", "none", "off":
		return "", true, nil
	case "warp":
		return "127.0.0.1:1082", false, nil
	case "sshtun":
		return "127.0.0.1:1081", false, nil
	}
	v = strings.TrimPrefix(v, "socks5://")
	if _, _, e := net.SplitHostPort(v); e != nil {
		return "", false, fmt.Errorf("portal: via %q — ожидается warp, sshtun, direct или socks5://host:port", c.Via)
	}
	return v, false, nil
}

// urlRe — публичная ссылка в выводе провайдера: https://xxx.a.pinggy.link
// (и общий случай http(s)://host[/path]).
var urlRe = regexp.MustCompile(`(?i)https?://[a-z0-9][a-z0-9.-]*\.[a-z]{2,}(?::\d+)?(?:[/?#][^\s"'<>]*)?`)

// tcpRe — публичный адрес TCP-туннеля (pinggy режим user=tcp):
// tcp://host:port или просто host:port в выводе.
var tcpRe = regexp.MustCompile(`(?i)(?:tcp://)?([a-z0-9][a-z0-9.-]*\.[a-z]{2,}):\d{1,5}`)

// tunnelRe — именно ссылка туннеля pinggy (а не служебные dashboard/docs).
var tunnelRe = regexp.MustCompile(`(?i)https?://[a-z0-9][a-z0-9-]*\.(?:a\.)?pinggy\.link(?:[/?#][^\s"'<>]*)?`)

// serviceHosts — служебные домены провайдеров, которые нельзя публиковать
// как «ссылку туннеля» (pinggy пишет в сессию ссылку на дашборд).
var serviceHosts = map[string]bool{
	"dashboard.pinggy.io": true,
	"pinggy.io":           true,
	"www.pinggy.io":       true,
	"docs.pinggy.io":      true,
}

// ParseURL достаёт публичную ссылку туннеля из текста: для HTTP-провайдеров —
// http(s)://…, для TCP-режима (pinggy user=tcp) — tcp://host:port.
func ParseURL(text string) string {
	if m := tcpRe.FindString(text); m != "" && strings.Contains(strings.ToLower(text), "tcp://") {
		if !strings.HasPrefix(strings.ToLower(m), "tcp://") {
			m = "tcp://" + m
		}
		return m
	}
	if u := tunnelRe.FindString(text); u != "" {
		return u
	}
	for _, u := range urlRe.FindAllString(text, -1) {
		if !serviceHost(u) {
			return u
		}
	}
	return ""
}

// serviceHost — ведёт ли ссылка на служебный домен провайдера.
func serviceHost(u string) bool {
	rest := strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	host := rest
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	return serviceHosts[strings.ToLower(host)]
}

// State — публикуемое состояние сервиса (run/portal.json).
type State struct {
	URL       string   `json:"url,omitempty"`
	Connected bool     `json:"connected"`
	Via       string   `json:"via"`
	Provider  string   `json:"provider"`
	Forwards  []string `json:"forwards"`
	Error     string   `json:"error,omitempty"`
	Updated   string   `json:"updated"`
}

// Runner — рабочий цикл: держит соединение, публикует ссылку, ротирует.
// Конфиг перечитывается по mtime в начале каждой итерации: панель правит
// файл (например, меняет endpoint sshtun/warp), сервис подхватывает сам.
type Runner struct {
	cfgPath string
	logf    func(string, ...any)

	mu     sync.Mutex
	cfg    Config
	cfgMod time.Time
	state  State
}

// NewRunner читает конфиг и создаёт рабочий цикл; logf может быть nil.
func NewRunner(cfgPath string, logf func(string, ...any)) (*Runner, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		return nil, err
	}
	r := &Runner{cfgPath: cfgPath, cfg: cfg, logf: logf}
	if fi, err := os.Stat(cfgPath); err == nil {
		r.cfgMod = fi.ModTime()
	}
	return r, nil
}

// reload перечитывает конфиг, если файл изменился.
func (r *Runner) reload() {
	fi, err := os.Stat(r.cfgPath)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !fi.ModTime().After(r.cfgMod) {
		return
	}
	r.cfgMod = fi.ModTime()
	cfg, err := Load(r.cfgPath)
	if err != nil {
		r.logf("portal: конфиг: %v", err)
		return
	}
	r.cfg = cfg
	r.logf("portal: конфиг перечитан (via=%s forwards=%d)", cfg.Via, len(cfg.Forwards))
}

func (r *Runner) snapshot() Config {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg
}

// State возвращает последний снимок.
func (r *Runner) State() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

func (r *Runner) setState(f func(*State)) {
	r.mu.Lock()
	f(&r.state)
	r.state.Updated = time.Now().Format(time.RFC3339)
	s := r.state
	urlFile := r.cfg.URLFile
	r.mu.Unlock()
	if urlFile != "" && s.URL != "" {
		_ = os.WriteFile(urlFile, []byte(s.URL+"\n"), 0o644)
	}
}

// setURL фиксирует публичную ссылку (первую за сеанс) и пишет её в файл.
func (r *Runner) setURL(u string, cfg Config) {
	if u == "" {
		return
	}
	r.logf("portal: публичная ссылка %s", u)
	r.setState(func(s *State) {
		s.URL = u
		s.Provider = cfg.Host
		s.Via = cfg.Via
	})
}

// changed — менялся ли файл конфига с прошлого чтения (и подхватывает правку).
func (r *Runner) changed() bool {
	fi, err := os.Stat(r.cfgPath)
	if err != nil {
		return false
	}
	r.mu.Lock()
	stale := fi.ModTime().After(r.cfgMod)
	r.mu.Unlock()
	if !stale {
		return false
	}
	r.reload()
	return true
}

// Run держит туннель до отмены контекста: ошибки — ретрай с паузой,
// по истечении RotateMinutes — плановое переподключение (новая ссылка).
// Правка конфига (например, смена endpoint sshtun/warp) применяется сразу:
// текущая сессия рвётся и переподключается с новыми настройками.
func (r *Runner) Run(ctx context.Context) error {
	backoff := 5 * time.Second
	for {
		r.reload()
		cfg := r.snapshot()
		if err := cfg.Validate(); err != nil {
			r.logf("portal: %v", err)
		} else if cfg.Enabled {
			started := time.Now()
			sctx, cancel := context.WithCancel(ctx)
			// слежение за конфигом: изменился — рвём сессию, применяем.
			go func() {
				tick := time.NewTicker(2 * time.Second)
				defer tick.Stop()
				for {
					select {
					case <-sctx.Done():
						return
					case <-tick.C:
						if r.changed() {
							cancel()
							return
						}
					}
				}
			}()
			err := r.session(sctx, cfg)
			cancel()
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				r.setState(func(s *State) { s.Connected = false; s.Error = err.Error() })
				r.logf("portal: сеанс: %v", err)
			}
			if time.Since(started) > time.Minute {
				backoff = 5 * time.Second // был нормальный сеанс — сбрасываем паузу
			}
		} else {
			r.logf("portal: выключен в конфиге")
			backoff = 30 * time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if backoff < time.Minute {
			backoff *= 2
		}
	}
}

// session — один сеанс: подключение, форварды, ожидание ротации.
// hostKeyCallback — пиннинг host key по отпечатку «SHA256:...» (как
// FingerprintHash=sha256 у ssh). Пустой пин оставляет прежнее поведение:
// ключ не проверяется, потому что пул хостов провайдера может его менять.
func (c Config) hostKeyCallback() ssh.HostKeyCallback {
	pin := strings.TrimSpace(c.HostKey)
	if pin == "" {
		return ssh.InsecureIgnoreHostKey()
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		got := ssh.FingerprintSHA256(key)
		if strings.EqualFold(got, pin) {
			return nil
		}
		return fmt.Errorf("host key %s не совпадает с пином %s", got, pin)
	}
}

func (r *Runner) session(ctx context.Context, cfg Config) error {
	key, err := os.ReadFile(cfg.KeyFile)
	if err != nil {
		return fmt.Errorf("ключ %s: %w", cfg.KeyFile, err)
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return fmt.Errorf("разбор ключа %s: %w", cfg.KeyFile, err)
	}

	var gotURL bool
	var urlMu sync.Mutex
	if strings.TrimSpace(cfg.HostKey) == "" {
		r.logf("portal: host_key не задан — host key провайдера не проверяется")
	}
	clientCfg := &ssh.ClientConfig{
		User: cfg.User,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		// Пиннинг, если в конфиге задан host_key; иначе — прежнее поведение
		// (общий пул хостов провайдера, см. комментарий к полю HostKey).
		HostKeyCallback: cfg.hostKeyCallback(),
		BannerCallback: func(b string) error {
			urlMu.Lock()
			defer urlMu.Unlock()
			if !gotURL {
				if u := ParseURL(b); u != "" {
					gotURL = true
					r.setURL(u, cfg)
				}
			}
			return nil
		},
		Timeout: 20 * time.Second,
	}

	conn, err := r.dial(ctx, cfg)
	if err != nil {
		return err
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port)), clientCfg)
	if err != nil {
		conn.Close()
		return err
	}
	// Часть провайдеров пишет ссылку в версию сервера, а не в баннер.
	if u := ParseURL(string(sshConn.ServerVersion())); u != "" {
		urlMu.Lock()
		gotURL = true
		urlMu.Unlock()
		r.setURL(u, cfg)
	}
	r.logf("portal: SSH-сервер провайдера: %s", trim(string(sshConn.ServerVersion())))

	client := ssh.NewClient(sshConn, chans, reqs)
	defer client.Close()
	r.setState(func(s *State) { s.Connected = true; s.Error = "" })

	// Провайдеры вроде pinggy печатают публичную ссылку в служебную сессию
	// (так делает обычный `ssh -R` без -N). Открываем сессию без TTY и
	// только ЧИТАЕМ её вывод: ничего не пишем, шелл не интерактивен.
	if sess, err := client.NewSession(); err == nil {
		scan := func(rd io.Reader) {
			buf := make([]byte, 2048)
			var acc []byte
			logged := false
			for {
				n, err := rd.Read(buf)
				if n > 0 {
					acc = append(acc, buf[:n]...)
					if len(acc) > 8192 {
						acc = acc[len(acc)-8192:]
					}
					if !logged {
						logged = true
						r.logf("portal: провайдер пишет: %q", trim(string(acc)))
					}
					urlMu.Lock()
					first := !gotURL
					urlMu.Unlock()
					if first {
						if u := ParseURL(string(acc)); u != "" {
							urlMu.Lock()
							gotURL = true
							urlMu.Unlock()
							r.setURL(u, cfg)
						}
					}
				}
				if err != nil {
					return
				}
			}
		}
		if out, err := sess.StdoutPipe(); err == nil {
			go scan(out)
		}
		if errOut, err := sess.StderrPipe(); err == nil {
			go scan(errOut)
		}
		// Pinggy начинает писать «ссылку» только после запроса сессии
		// (так ведёт себя обычный `ssh -R` без -N). Терминала не просим,
		// ничего не отправляем — только читаем ответ провайдера.
		go func() {
			if err := sess.Shell(); err != nil {
				r.logf("portal: служебная сессия: %v", err)
			}
		}()
	} else {
		r.logf("portal: служебная сессия провайдера: %v", err)
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.RotateMinutes)*time.Minute)
	defer cancel()

	// Публикуемый наружу SOCKS5 с паролем: поднимаем до форвардов, чтобы
	// remote-порт сразу видел живой local. Порт закрывается вместе с сессией.
	if cfg.AuthListen != "" {
		authLn, err := r.serveAuthSocks(ctx, cfg)
		if err != nil {
			return err
		}
		defer authLn.Close()
	}

	listeners := make([]net.Listener, 0, len(cfg.Forwards))
	for _, f := range cfg.Forwards {
		addr := fmt.Sprintf("0.0.0.0:%d", f.RemotePort)
		ln, err := client.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("форвард %s: %w", f.Local, err)
		}
		listeners = append(listeners, ln)
		label := fmt.Sprintf("%s -> %s", ln.Addr().String(), f.Local)
		r.setState(func(s *State) { s.Forwards = append(s.Forwards, label) })
		r.logf("portal: форвард %s", label)
		go r.forward(ctx, ln, f.Local)
	}

	r.logf("portal: сеанс установлен (via=%s), ротация через %d мин", cfg.Via, cfg.RotateMinutes)
	<-ctx.Done()
	for _, ln := range listeners {
		_ = ln.Close()
	}
	r.logf("portal: ротация/остановка — переподключение")
	r.setState(func(s *State) { s.Connected = false; s.Forwards = nil; s.URL = "" })
	return nil
}

// forward — accept-цикл одного remote-листенера: удалённое соединение
// прокидывается на локальный адрес. Работает до закрытия листенера.
func (r *Runner) forward(ctx context.Context, ln net.Listener, local string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			l, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", local)
			if err != nil {
				_ = c.Close()
				return
			}
			go func() { _, _ = io.Copy(l, c); l.Close() }()
			_, _ = io.Copy(c, l)
			c.Close()
		}(c)
	}
}

// dial открывает TCP до SSH-сервера провайдера — напрямую или через SOCKS5.
func (r *Runner) dial(ctx context.Context, cfg Config) (net.Conn, error) {
	return dialTarget(ctx, cfg, net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port)))
}

// dialTarget открывает TCP до произвольного адреса через выход из конфига:
// напрямую или SOCKS5 (warp/sshtun/свой). Используется и SSH-сеансом, и
// локальным SOCKS5 с авторизацией.
func dialTarget(ctx context.Context, cfg Config, target string) (net.Conn, error) {
	proxyAddr, direct, err := cfg.ProxyAddr()
	if err != nil {
		return nil, err
	}
	if direct {
		return (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", target)
	}
	return socksDial(ctx, proxyAddr, cfg.SocksUser, cfg.SocksPass, target)
}

// socksDial — клиент SOCKS5 (CONNECT, без UDP) для выхода через warp/sshtun.
func socksDial(ctx context.Context, proxyAddr, user, pass, target string) (net.Conn, error) {
	c, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("socks5 %s: %w", proxyAddr, err)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(20 * time.Second)
	}
	_ = c.SetDeadline(deadline)

	// приветствие: 5 = user/pass, 0 = без авторизации
	methods := []byte{0x05, 0x01, 0x00}
	if user != "" {
		methods = []byte{0x05, 0x02, 0x00, 0x02}
	}
	if _, err := c.Write(methods); err != nil {
		c.Close()
		return nil, err
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil {
		c.Close()
		return nil, err
	}
	if buf[0] != 0x05 || buf[1] == 0xFF {
		c.Close()
		return nil, fmt.Errorf("socks5: сервер не принял метод")
	}
	if buf[1] == 0x02 {
		if err := socksAuth(c, user, pass); err != nil {
			c.Close()
			return nil, err
		}
	}

	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		c.Close()
		return nil, err
	}
	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil {
		c.Close()
		return nil, err
	}
	req := []byte{0x05, 0x01, 0x00}
	if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
		req = append(req, 0x01)
		req = append(req, ip.To4()...)
	} else {
		if len(host) > 255 {
			c.Close()
			return nil, fmt.Errorf("socks5: слишком длинное имя %q", host)
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	req = append(req, byte(port>>8), byte(port))
	if _, err := c.Write(req); err != nil {
		c.Close()
		return nil, err
	}
	resp := make([]byte, 4)
	if _, err := io.ReadFull(c, resp); err != nil {
		c.Close()
		return nil, err
	}
	if resp[1] != 0x00 {
		c.Close()
		return nil, fmt.Errorf("socks5: CONNECT отклонён (код %d)", resp[1])
	}
	switch resp[3] {
	case 0x01:
		_, err = io.ReadFull(c, make([]byte, 4+2))
	case 0x03:
		if _, err = io.ReadFull(c, make([]byte, 1)); err == nil {
			n := make([]byte, 1)
			if _, err = io.ReadFull(c, n); err == nil {
				_, err = io.ReadFull(c, make([]byte, int(n[0])+2))
			}
		}
	case 0x04:
		_, err = io.ReadFull(c, make([]byte, 16+2))
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

func socksAuth(c net.Conn, user, pass string) error {
	req := []byte{0x01, byte(len(user))}
	req = append(req, user...)
	req = append(req, byte(len(pass)))
	req = append(req, pass...)
	if _, err := c.Write(req); err != nil {
		return err
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(c, resp); err != nil {
		return err
	}
	if resp[1] != 0x00 {
		return fmt.Errorf("socks5: неверные user/pass")
	}
	return nil
}

// trim укорачивает длинные строки для лога.
func trim(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

// Load читает конфиг.
func Load(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("конфиг %s: %w", path, err)
	}
	return c, nil
}

// Save пишет конфиг атомарно (temp + rename, 0600): панель правит файл,
// демон перечитывает его по mtime — половину файла он не должен увидеть.
func Save(path string, c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

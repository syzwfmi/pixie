package proxyx

// proxy.go — два независимых SOCKS5-листенера с разным выходом в интернет:
//
//	ssh  — CONNECT'ы уходят через SSH-туннель (аналог `ssh -D`, но в процессе
//	       и без внешнего бинарника), сам туннель держится и переподнимается;
//	warp — CONNECT'ы уходят в WARP (WireGuard + gVisor netstack, см. warp.go).
//
// Конфиг — один JSON на диске, правится из панели и применяется перечитыванием:
// перезапуск pixie (а значит, NBD/NFS у работающей VM) для этого не нужен.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	xproxy "golang.org/x/net/proxy"
)

// warpSocksAddr — где слушает SOCKS5 собственного WARP (pixie-warpp, :1082).
// "via": "warp" разворачивается в этот адрес, чтобы конфиг не зависел от того,
// на каком порту кто-то поднял WARP вручную.
const warpSocksAddr = "127.0.0.1:1082"

type sshConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password,omitempty"`
	Key      string `json:"key,omitempty"`      // приватный ключ текстом
	KeyFile  string `json:"key_file,omitempty"` // или путь на телефоне
	HostKey  string `json:"host_key,omitempty"` // необязательный pin: "SHA256:..."
	// ViaUser/ViaPass — если SOCKS5 на пути (via) требует авторизацию: включаем
	// пароль на WARP-выходе, но свой же sshtun продолжает через него ходить.
	ViaUser   string `json:"via_user,omitempty"`
	ViaPass   string `json:"via_pass,omitempty"`
	Keepalive int    `json:"keepalive,omitempty"` // секунды, 0 = 30
	// Via — как дозваниваться до Host:
	//
	//	"" | "direct" — напрямую (обычный случай);
	//	"warp"        — через собственный WARP телефона (127.0.0.1:1082);
	//	"host:port"   — через любой SOCKS5 (схема socks5:// необязательна).
	//
	// "warp" нужен, когда провайдер блокирует адрес SSH-сервера по IP: прямой
	// TCP не открывается вовсе, а через WARP — да. Имя хоста уходит в SOCKS5
	// как ATYP=3, так что резолвит его туннель, а не местный DNS.
	Via string `json:"via,omitempty"`
}

// sshVia разбирает поле via: возвращает адрес SOCKS5 и «напрямую ли».
func sshVia(via string) (socksAddr string, direct bool, err error) {
	v := strings.ToLower(strings.TrimSpace(via))
	switch v {
	case "", "direct", "none", "off":
		return "", true, nil
	case "warp":
		return warpSocksAddr, false, nil
	}
	v = strings.TrimPrefix(v, "socks5://")
	if _, _, splitErr := net.SplitHostPort(v); splitErr != nil {
		return "", false, fmt.Errorf("via %q: ожидается direct, warp или host:port", via)
	}
	return v, false, nil
}

type EgressConfig struct {
	Enabled  bool       `json:"enabled"`
	Listen   string     `json:"listen"`
	Allow    []string   `json:"allow,omitempty"` // CIDR; пусто = -allow процесса
	User     string     `json:"user,omitempty"`
	Password string     `json:"password,omitempty"`
	HTTP     httpConfig `json:"http"` // опциональный HTTP(S)-прокси на том же туннеле
	SSH      sshConfig  `json:"ssh"`
	WARP     warpConfig `json:"warp"`
}

type Config struct {
	SSH  EgressConfig `json:"ssh"`
	WARP EgressConfig `json:"warp"`
}

func DefaultConfig() Config {
	return Config{
		SSH: EgressConfig{
			Listen: "0.0.0.0:1081",
			HTTP:   httpConfig{Listen: "0.0.0.0:1083"},
			SSH:    sshConfig{Port: 22, Keepalive: 30},
		},
		WARP: EgressConfig{
			Listen: "0.0.0.0:1082",
			HTTP:   httpConfig{Listen: "0.0.0.0:1084"},
			WARP:   warpConfig{MTU: 1280},
		},
	}
}

type Status struct {
	Name      string      `json:"name"`
	Enabled   bool        `json:"enabled"`
	Listen    string      `json:"listen"`
	Port      int         `json:"port"`
	Active    int64       `json:"active"`
	Total     uint64      `json:"total"`
	BytesUp   uint64      `json:"bytes_up"`
	BytesDown uint64      `json:"bytes_down"`
	Denied    uint64      `json:"denied"`
	Upstream  string      `json:"upstream,omitempty"`
	Method    string      `json:"method,omitempty"`
	State     string      `json:"state,omitempty"`
	Since     string      `json:"since,omitempty"`
	Handshake int64       `json:"handshake_age,omitempty"`
	Rx        int64       `json:"rx,omitempty"`
	Tx        int64       `json:"tx,omitempty"`
	Error     string      `json:"error,omitempty"`
	HTTP      *HTTPStatus `json:"http,omitempty"`
	Egress    *Egress     `json:"egress,omitempty"`
	// Alive заполняет панель по свежести снимка: процесс пишет только «свои»
	// статусы, и по одному файлу нельзя понять, жив ли конкретный юнит.
	Alive bool `json:"alive"`
}

type Manager struct {
	path string
	logf func(string, ...any)
	base []*net.IPNet // -allow процесса, если у листенера свой список пуст
	// role ограничивает процесс одним листенером: SSH и WARP разведены по
	// разным юнитам, чтобы перезапуск WARP не рвал SSH-туннель.
	role string
	// flat — файл содержит одну секцию целиком (etc/sshtun.json,
	// etc/warpp.json), а не общий {"ssh":…,"warp":…}. Так живут оба
	// iOS-процесса; Android по-прежнему читает один комбинированный файл.
	flat bool

	applyMu sync.Mutex
	mu      sync.Mutex
	cfg     Config
	insts   map[string]*proxyInstance
	egress  map[string]Egress
}

type proxyInstance struct {
	name     string
	cfg      EgressConfig
	srv      *socksServer
	http     *httpProxyServer
	ssh      *sshTunnel
	warp     warpEgress
	started  time.Time
	upstream string
	err      string
}

func NewManager(path string, base []*net.IPNet, logf func(string, ...any)) *Manager {
	return NewManagerRole("", path, base, logf)
}

// NewManagerSection — процесс одного выхода со своим файлом (etc/sshtun.json
// или etc/warpp.json). Файл содержит только эту секцию, поэтому role здесь
// обязателен, а общий формат не читается.
func NewManagerSection(role, path string, base []*net.IPNet, logf func(string, ...any)) *Manager {
	m := NewManagerRole(role, path, base, logf)
	m.flat = true
	return m
}

// NewManagerRole — менеджер, который обслуживает только один выход ("ssh" или
// "warp"). Пустая роль — оба листенера в одном процессе (Android, откат).
//
// Зачем: `launchctl kickstart com.pixie.proxy` рвёт всё, что живёт в процессе,
// включая SOCKS5, через который идёт SSH-сессия пользователя. Пока WARP крутился
// там же, любой его перезапуск означал потерю SSH. Теперь это два юнита.
func NewManagerRole(role, path string, base []*net.IPNet, logf func(string, ...any)) *Manager {
	m := &Manager{path: path, logf: logf, base: base, role: role,
		insts: make(map[string]*proxyInstance), egress: make(map[string]Egress),
		cfg: DefaultConfig()}
	return m
}

// names — какие листенеры обслуживает этот процесс, в стабильном порядке.
func (m *Manager) names() []string {
	if m.role == "ssh" || m.role == "warp" {
		return []string{m.role}
	}
	return []string{"ssh", "warp"}
}

func (m *Manager) allows(name string) bool {
	for _, n := range m.names() {
		if n == name {
			return true
		}
	}
	return false
}

// readConfig читает свой файл: в flat-режиме это одна секция, иначе общий
// {"ssh":…,"warp":…}. Отсутствующий или битый файл — дефолт, без паники.
func (m *Manager) readConfig() Config {
	if !m.flat {
		cfg, err := ReadConfig(m.path)
		if err != nil {
			m.logf("proxy: конфиг %s не разобран (%v), беру дефолт", m.path, err)
		}
		return cfg
	}
	sec, err := ReadSection(m.path, m.role)
	if err != nil {
		m.logf("proxy: конфиг %s не разобран (%v), беру дефолт", m.path, err)
	}
	cfg := DefaultConfig()
	if m.role == SectionWARP {
		cfg.WARP = sec
	} else {
		cfg.SSH = sec
	}
	return cfg
}

// Load читает конфиг (если файла нет — дефолт) и поднимает включённые листенеры.
func (m *Manager) Load() {
	cfg := m.readConfig()
	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
	m.apply()
}

// Config отдаёт конфиг с вырезанными секретами: панель показывает, что пароль
// или ключ заданы, но не пересылает их обратно в браузер.
func (m *Manager) Config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	return MaskConfig(m.cfg)
}

func maskSecret(s string) string {
	if s == "" {
		return ""
	}
	return maskPlaceholder
}

// maskPlaceholder — то, что панель получает вместо секрета и должна вернуть
// обратно нетронутым, чтобы Save оставил старое значение.
const maskPlaceholder = "••••••"

func (m *Manager) Stop() {
	m.mu.Lock()
	insts := m.insts
	m.insts = make(map[string]*proxyInstance)
	m.mu.Unlock()
	for _, inst := range insts {
		inst.stop()
	}
}

// Save принимает конфиг из панели. Пустой секрет (или маска, которую панель
// показала вместо него) означает «оставить как было» — иначе перерисовка формы
// затирала бы пароли и ключи.
func (m *Manager) Save(next Config) error {
	m.mu.Lock()
	prev := m.cfg
	m.mu.Unlock()

	next = mergeSecrets(prev, next)
	if err := validateConfig(next); err != nil {
		return err
	}
	if m.flat {
		sec := next.SSH
		if m.role == SectionWARP {
			sec = next.WARP
		}
		if err := WriteSection(m.path, m.role, sec); err != nil {
			return err
		}
	} else if err := WriteConfig(m.path, next); err != nil {
		return err
	}
	m.applyConfig(next)
	return nil
}

// applyConfig применяет уже провалидированный конфиг, перезапуская только
// изменившиеся листенеры: правка SSH-настроек не рвёт живой WARP-туннель.
func (m *Manager) applyConfig(next Config) {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()

	m.mu.Lock()
	prev := m.cfg
	m.cfg = next
	m.mu.Unlock()

	if !sameEgress(prev.SSH, next.SSH) && m.allows("ssh") {
		m.restartLocked("ssh")
	}
	if !sameEgress(prev.WARP, next.WARP) && m.allows("warp") {
		m.restartLocked("warp")
	}
}

// sameEgress сравнивает две секции через сериализацию: в Allow лежит срез,
// поэтому обычное == для них не работает.
func sameEgress(a, b EgressConfig) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

func validateConfig(c Config) error {
	for name, e := range map[string]EgressConfig{"ssh": c.SSH, "warp": c.WARP} {
		if e.Listen == "" {
			return fmt.Errorf("%s: пустой listen", name)
		}
		if _, _, err := net.SplitHostPort(e.Listen); err != nil {
			return fmt.Errorf("%s: listen %q: %w", name, e.Listen, err)
		}
		if e.Enabled && name == "ssh" {
			if e.SSH.Host == "" {
				return errors.New("ssh: не задан host")
			}
			if e.SSH.User == "" {
				return errors.New("ssh: не задан user")
			}
			if e.SSH.Password == "" && e.SSH.Key == "" && e.SSH.KeyFile == "" {
				return errors.New("ssh: нужен пароль или приватный ключ")
			}
		}
		if e.Enabled && name == "warp" {
			if e.WARP.mode() == "wireguard" {
				if _, err := parseWGIni(e.WARP.Config); err != nil {
					return fmt.Errorf("warp: %w", err)
				}
			} else if _, err := parseMasqueAccount(e.WARP.Masque.Account); err != nil {
				return fmt.Errorf("warp: %w", err)
			}
		}
		// Авторизацию SOCKS и HTTP включают одним user: socks.go и
		// httpproxy.go смотрят только на него. Пароль необязателен (пустой
		// допустим), поэтому требовать его при заданном user нельзя.
		if e.HTTP.Enabled {
			if !e.Enabled {
				return fmt.Errorf("%s: http-прокси не имеет смысла при выключенном туннеле", name)
			}
			if e.HTTP.Listen == "" {
				return fmt.Errorf("%s: http: пустой listen", name)
			}
			if _, _, err := net.SplitHostPort(e.HTTP.Listen); err != nil {
				return fmt.Errorf("%s: http listen %q: %w", name, e.HTTP.Listen, err)
			}
		}
		for _, c := range e.Allow {
			if _, _, err := net.ParseCIDR(c); err != nil {
				return fmt.Errorf("%s: allow %q: %w", name, c, err)
			}
		}
	}
	return nil
}

// apply останавливает старые листенеры и поднимает те, что включены сейчас.
func (m *Manager) apply() {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	for _, name := range m.names() {
		m.restartLocked(name)
	}
}

// Restart перезапускает один листенер (кнопка «перезапустить» в панели).
func (m *Manager) Restart(name string) error {
	if !m.allows(name) {
		return fmt.Errorf("неизвестный прокси %q", name)
	}
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.restartLocked(name)
	return nil
}

// Egresses отдаёт последний результат проверки выхода по каждому листенеру.
func (m *Manager) Egresses() map[string]Egress {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]Egress, len(m.egress))
	for k, v := range m.egress {
		out[k] = v
	}
	return out
}

// Monitor периодически проверяет, выходит ли путь в сеть через каждый
// включённый листенер. Проверка идёт снаружи — обычным SOCKS5-запросом на
// 127.0.0.1, то есть тем же путём, которым пойдёт клиент.
func (m *Manager) Monitor(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = 5 * time.Minute
	}
	m.probeEgress()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			m.probeEgress()
		}
	}
}

func (m *Manager) probeEgress() {
	type job struct {
		name string
		cfg  EgressConfig
	}
	m.mu.Lock()
	var jobs []job
	for _, n := range m.names() {
		inst, ok := m.insts[n]
		if !ok || !inst.cfg.Enabled || inst.srv == nil {
			continue
		}
		jobs = append(jobs, job{n, inst.cfg})
	}
	m.mu.Unlock()

	for _, j := range jobs {
		res := ProbeEgress(j.cfg.Listen, j.cfg.User, j.cfg.Password, 25*time.Second)
		res.At = time.Now().UTC().Format(time.RFC3339)
		m.mu.Lock()
		prev, had := m.egress[j.name]
		m.egress[j.name] = res
		m.mu.Unlock()
		// Логируем только смену состояния, иначе раз в минуту один и тот же OK.
		switch {
		case !had || prev.OK != res.OK || (res.Error != "" && res.Error != prev.Error):
			if res.OK {
				m.logf("proxy %s: выход в сеть есть (%s, %d мс)", j.name, res.ExitIP, res.Ms)
			} else {
				m.logf("proxy %s: выхода в сеть нет: %s", j.name, res.Error)
			}
		}
	}
}

// restartLocked перезапускает один листенер; applyMu должен быть уже взят.
func (m *Manager) restartLocked(name string) {
	m.mu.Lock()
	cfg := m.cfg
	old := m.insts[name]
	m.mu.Unlock()
	if old != nil {
		old.stop()
	}

	var ecfg EgressConfig
	switch name {
	case "ssh":
		ecfg = cfg.SSH
	case "warp":
		ecfg = cfg.WARP
	default:
		return
	}
	inst := m.start(name, ecfg)
	m.mu.Lock()
	m.insts[name] = inst
	m.mu.Unlock()
	// Свежий листенер — сразу проверяем, выходит ли через него трафик.
	go func() {
		time.Sleep(5 * time.Second)
		m.probeEgress()
	}()
}

// Test прогоняет один CONNECT через выбранный выход и возвращает задержку.
// Полезно, чтобы отличить «сломан WARP» от «сломан интернет»: для direct
// используется обычный dial, без туннеля.
func (m *Manager) Test(name, target string) (time.Duration, error) {
	if target == "" {
		target = "example.com:443"
	}
	if name == "direct" {
		started := time.Now()
		d := &net.Dialer{Timeout: 10 * time.Second}
		c, err := d.Dial("tcp", target)
		if err != nil {
			return time.Since(started), err
		}
		_ = c.Close()
		return time.Since(started), nil
	}

	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	var ecfg EgressConfig
	switch name {
	case "ssh":
		ecfg = cfg.SSH
	case "warp":
		ecfg = cfg.WARP
	default:
		return 0, fmt.Errorf("неизвестный прокси %q", name)
	}
	if !ecfg.Enabled {
		return 0, fmt.Errorf("%s: листенер выключен", name)
	}
	// Проверка снаружи, через SOCKS5-порт: тот же путь, которым пойдёт клиент.
	return Probe(ecfg.Listen, ecfg.User, ecfg.Password, target, 20*time.Second)
}

func (m *Manager) start(name string, ecfg EgressConfig) *proxyInstance {
	inst := &proxyInstance{name: name, cfg: ecfg, started: time.Now()}
	if !ecfg.Enabled {
		inst.err = ""
		return inst
	}

	allow, err := parseCIDRs(ecfg.Allow, m.base)
	if err != nil {
		inst.err = err.Error()
		return inst
	}

	dial, err := m.upstream(inst, ecfg)
	if err != nil {
		inst.err = err.Error()
		m.logf("proxy %s: %v", name, err)
		return inst
	}
	// Адреса самого телефона (панель, :80, локальные сервисы) обслуживаем
	// напрямую: в туннеле их нет, а системный прокси на pixie иначе не даст
	// открыть даже собственную панель.
	dial = bypassLocal(dial)

	srv, err := newSocksServer(name, ecfg.Listen, allow, ecfg.User, ecfg.Password, dial, m.logf)
	if err != nil {
		inst.err = "listen: " + err.Error()
		m.logf("proxy %s: listen %s: %v", name, ecfg.Listen, err)
		if inst.warp != nil {
			inst.warp.Close()
			inst.warp = nil
		}
		return inst
	}
	inst.srv = srv
	m.logf("proxy %s: слушает %s, upstream=%s", name, ecfg.Listen, inst.upstream)

	// HTTP(S)-прокси — отдельный листенер на том же dialer'е, поэтому он
	// делит с SOCKS туннель, allow-list и учётные данные.
	if ecfg.HTTP.Enabled {
		hs, err := newHTTPProxyServer(name+"-http", ecfg.HTTP.Listen, allow,
			ecfg.User, ecfg.Password, dial, m.logf)
		if err != nil {
			inst.err = "http listen: " + err.Error()
			m.logf("proxy %s: http listen %s: %v", name, ecfg.HTTP.Listen, err)
		} else {
			inst.http = hs
			m.logf("proxy %s: http-прокси слушает %s", name, ecfg.HTTP.Listen)
		}
	}
	return inst
}

func (m *Manager) upstream(inst *proxyInstance, ecfg EgressConfig) (dialFunc, error) {
	switch inst.name {
	case "ssh":
		t := &sshTunnel{cfg: ecfg.SSH, logf: m.logf}
		inst.ssh = t
		inst.upstream = fmt.Sprintf("ssh %s@%s:%d", ecfg.SSH.User, ecfg.SSH.Host, portOr(ecfg.SSH.Port))
		if v := strings.TrimSpace(ecfg.SSH.Via); v != "" {
			if via, direct, err := sshVia(v); err == nil && !direct {
				if strings.EqualFold(v, "warp") {
					inst.upstream += " via warp " + via
				} else {
					inst.upstream += " via socks5 " + via
				}
			}
		}
		// Соединяемся заранее, чтобы панель сразу показала состояние; неудача
		// не фатальна — переподключение произойдёт на первом запросе.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := t.Connect(ctx); err != nil {
				m.logf("proxy ssh: %v", err)
			}
		}()
		return t.DialContext, nil
	case "warp":
		if ecfg.WARP.mode() == "wireguard" {
			w, err := newWarpTunnel(ecfg.WARP, m.logf)
			if err != nil {
				return nil, err
			}
			inst.warp = w
			if w.ini != nil {
				inst.upstream = "warp wireguard " + w.ini.endpoint
			}
			return w.DialContext, nil
		}
		w, err := newMasqueTunnel(ecfg.WARP, m.logf)
		if err != nil {
			return nil, err
		}
		inst.warp = w
		inst.upstream = fmt.Sprintf("warp masque %s", strings.Join(w.Methods(), " → "))
		return w.DialContext, nil
	}
	return nil, fmt.Errorf("неизвестный прокси %q", inst.name)
}

func parseCIDRs(list []string, fallback []*net.IPNet) ([]*net.IPNet, error) {
	if len(list) == 0 {
		return fallback, nil
	}
	var out []*net.IPNet
	for _, s := range list {
		_, n, err := net.ParseCIDR(strings.TrimSpace(s))
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func portOr(p int) int {
	if p == 0 {
		return 22
	}
	return p
}

func (inst *proxyInstance) stop() {
	if inst.srv != nil {
		_ = inst.srv.Close()
	}
	if inst.http != nil {
		_ = inst.http.Close()
		inst.http = nil
	}
	if inst.warp != nil {
		inst.warp.Close()
		inst.warp = nil
	}
	if inst.ssh != nil {
		inst.ssh.Close()
	}
}

func (m *Manager) Status() []Status {
	m.mu.Lock()
	insts := make([]*proxyInstance, 0, len(m.insts))
	for _, n := range m.names() {
		if inst, ok := m.insts[n]; ok {
			insts = append(insts, inst)
		}
	}
	egress := make(map[string]Egress, len(m.egress))
	for k, v := range m.egress {
		egress[k] = v
	}
	m.mu.Unlock()

	out := make([]Status, 0, len(insts))
	for _, inst := range insts {
		st := Status{
			Name:     inst.name,
			Enabled:  inst.cfg.Enabled,
			Listen:   inst.cfg.Listen,
			Upstream: inst.upstream,
			Error:    inst.err,
		}
		if inst.srv != nil {
			st.Port = inst.srv.Port()
			st.Active = inst.srv.stats.active.Load()
			st.Total = inst.srv.stats.total.Load()
			st.BytesUp = inst.srv.stats.bytesUp.Load()
			st.BytesDown = inst.srv.stats.bytesDown.Load()
			st.Denied = inst.srv.stats.denied.Load()
			st.State = "listening"
			st.Since = inst.started.UTC().Format(time.RFC3339)
		} else if inst.cfg.Enabled {
			st.State = "error"
		} else {
			st.State = "off"
		}
		if inst.ssh != nil {
			conn, since, lastErr := inst.ssh.State()
			if conn {
				st.State = "connected"
				st.Since = since.UTC().Format(time.RFC3339)
			} else if st.State == "listening" {
				st.State = "reconnecting"
			}
			if lastErr != nil && st.Error == "" {
				st.Error = lastErr.Error()
			}
		}
		if inst.warp != nil {
			ws := inst.warp.Stats()
			st.Rx, st.Tx = ws.Rx, ws.Tx
			if ws.Method != "" {
				st.Method = ws.Method
				st.Upstream = "warp " + ws.Method
			} else if ws.Endpoint != "" {
				st.Upstream = "warp " + ws.Endpoint
			}
			if !ws.Since.IsZero() {
				st.Handshake = int64(time.Since(ws.Since).Seconds())
			}
			switch ws.State {
			case "tunnel":
				if st.State == "listening" {
					st.State = "tunnel"
				}
			case "error":
				if st.Error == "" && ws.Error != "" {
					st.Error = ws.Error
				}
			}
		}
		if e, ok := egress[inst.name]; ok {
			st.Egress = &e
		}
		if inst.cfg.HTTP.Enabled {
			hs := &HTTPStatus{Listen: inst.cfg.HTTP.Listen, State: "off"}
			if inst.http != nil {
				hs.State = "listening"
				hs.Port = inst.http.Port()
				hs.Active = inst.http.stats.active.Load()
				hs.Total = inst.http.stats.total.Load()
				hs.BytesUp = inst.http.stats.bytesUp.Load()
				hs.BytesDown = inst.http.stats.bytesDown.Load()
				hs.Denied = inst.http.stats.denied.Load()
			} else {
				hs.State = "error"
				hs.Error = inst.err
			}
			st.HTTP = hs
		}
		out = append(out, st)
	}
	return out
}

// --- SSH ---

type sshTunnel struct {
	cfg  sshConfig
	logf func(string, ...any)

	mu      sync.Mutex
	client  *ssh.Client
	since   time.Time
	lastErr error
}

func (t *sshTunnel) Close() {
	t.mu.Lock()
	c := t.client
	t.client = nil
	t.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

func (t *sshTunnel) State() (connected bool, since time.Time, lastErr error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.client != nil, t.since, t.lastErr
}

func (t *sshTunnel) Connect(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.client != nil {
		return nil
	}
	c, err := t.dialLocked(ctx)
	if err != nil {
		t.lastErr = err
		return err
	}
	t.client = c
	t.since = time.Now()
	t.lastErr = nil
	t.logf("ssh: туннель поднят %s@%s:%d", t.cfg.User, t.cfg.Host, portOr(t.cfg.Port))
	go t.keepalive(c)
	go func() {
		_ = c.Wait()
		t.mu.Lock()
		if t.client == c {
			t.client = nil
			t.lastErr = errors.New("соединение закрыто")
		}
		t.mu.Unlock()
	}()
	return nil
}

func (t *sshTunnel) dialLocked(ctx context.Context) (*ssh.Client, error) {
	auth, err := t.authMethods()
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ClientConfig{
		User:            t.cfg.User,
		Auth:            auth,
		Timeout:         15 * time.Second,
		HostKeyCallback: t.hostKeyCallback(),
	}
	addr := net.JoinHostPort(t.cfg.Host, fmt.Sprint(portOr(t.cfg.Port)))
	raw, err := t.dial(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("ssh %s: %w", addr, err)
	}
	conn, chans, reqs, err := ssh.NewClientConn(raw, addr, cfg)
	if err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("ssh %s: %w", addr, err)
	}
	return ssh.NewClient(conn, chans, reqs), nil
}

// dial открывает TCP до SSH-сервера. Если задан via, дозванивается через
// SOCKS5 — свой WARP ("warp") или произвольный адрес: провайдер может резать
// адрес SSH-сервера по IP, и тогда прямой TCP просто не открывается. Имя
// хоста уходит в SOCKS5 как ATYP=3, поэтому резолвит его туннель — местный DNS
// в этом пути не участвует.
func (t *sshTunnel) dial(ctx context.Context, addr string) (net.Conn, error) {
	fwd := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	via, direct, err := sshVia(t.cfg.Via)
	if err != nil {
		return nil, err
	}
	if direct {
		return fwd.DialContext(ctx, "tcp", addr)
	}
	d, err := xproxy.SOCKS5("tcp", via, viaAuth(t.cfg.ViaUser, t.cfg.ViaPass), fwd)
	if err != nil {
		return nil, fmt.Errorf("via %s: %w", via, err)
	}
	// socks5 из x/net/proxy DialContext не реализует: контекст здесь только
	// ограничивает ожидание на уровне вызывающего, а таймаут задаёт fwd.
	if xd, ok := d.(xproxy.ContextDialer); ok {
		return xd.DialContext(ctx, "tcp", addr)
	}
	return d.Dial("tcp", addr)
}

// viaAuth — авторизация для SOCKS5 на пути via (nil, если не задана).
func viaAuth(user, pass string) *xproxy.Auth {
	if user == "" {
		return nil
	}
	return &xproxy.Auth{User: user, Password: pass}
}

func (t *sshTunnel) authMethods() ([]ssh.AuthMethod, error) {
	var out []ssh.AuthMethod
	key := t.cfg.Key
	if key == "" && t.cfg.KeyFile != "" {
		b, err := os.ReadFile(t.cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("ключ %s: %w", t.cfg.KeyFile, err)
		}
		key = string(b)
	}
	if key != "" {
		signer, err := ssh.ParsePrivateKey([]byte(key))
		if err != nil {
			return nil, fmt.Errorf("приватный ключ: %w", err)
		}
		out = append(out, ssh.PublicKeys(signer))
	}
	if t.cfg.Password != "" {
		out = append(out, ssh.Password(t.cfg.Password),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = t.cfg.Password
				}
				return answers, nil
			}))
	}
	if len(out) == 0 {
		return nil, errors.New("нет способа аутентификации")
	}
	return out, nil
}

func (t *sshTunnel) hostKeyCallback() ssh.HostKeyCallback {
	pin := strings.TrimSpace(t.cfg.HostKey)
	if pin == "" {
		return ssh.InsecureIgnoreHostKey()
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		sum := sha256.Sum256(key.Marshal())
		got := "SHA256:" + sshFingerprint(sum[:])
		if strings.EqualFold(got, pin) {
			return nil
		}
		return fmt.Errorf("host key %s не совпадает с пином %s", got, pin)
	}
}

// sshFingerprint — base64 без padding, как в OpenSSH.
func sshFingerprint(sum []byte) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var b strings.Builder
	for i := 0; i < len(sum); i += 3 {
		var chunk [3]byte
		n := copy(chunk[:], sum[i:])
		v := uint32(chunk[0])<<16 | uint32(chunk[1])<<8 | uint32(chunk[2])
		for j := 0; j < 4; j++ {
			if j*6 >= n*8 {
				break
			}
			b.WriteByte(alphabet[(v>>uint(18-j*6))&0x3f])
		}
	}
	return b.String()
}

func (t *sshTunnel) keepalive(c *ssh.Client) {
	period := time.Duration(t.cfg.Keepalive) * time.Second
	if period <= 0 {
		period = 30 * time.Second
	}
	tick := time.NewTicker(period)
	defer tick.Stop()
	for range tick.C {
		done := make(chan error, 1)
		go func() {
			_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.logf("ssh: keepalive: %v, переподключусь", err)
				_ = c.Close()
				return
			}
		case <-time.After(10 * time.Second):
			t.logf("ssh: keepalive не ответил за 10 с, переподключусь")
			_ = c.Close()
			return
		}
	}
}

func (t *sshTunnel) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, fmt.Errorf("ssh: %s не поддерживается (только tcp)", network)
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := t.Connect(ctx); err != nil {
			lastErr = err
			continue
		}
		t.mu.Lock()
		c := t.client
		t.mu.Unlock()
		if c == nil {
			lastErr = errors.New("ssh: нет соединения")
			continue
		}
		conn, err := c.DialContext(ctx, "tcp", addr)
		if err == nil {
			return conn, nil
		}
		lastErr = err
		// Туннель мог умереть (сменился IP, уснул телефон) — сбрасываем и
		// пробуем ещё раз уже на новом соединении.
		t.mu.Lock()
		if t.client == c {
			t.client = nil
			t.lastErr = err
		}
		t.mu.Unlock()
		_ = c.Close()
	}
	return nil, lastErr
}

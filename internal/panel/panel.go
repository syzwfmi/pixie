// Package panel — /panel: админка pixie, отдельный http.Handler.
//
// Всё состояние читается штатными средствами iOS: launchctl print/kickstart/
// bootstrap/bootout для юнитов, ps для uptime, dial для портов. Никаких
// дополнительных демонов и файлов состояния — панель живёт внутри процесса и
// умирает вместе с ним; SOCKS-туннели приходят снаружи как *proxyx.Manager.
//
// Пакет не знает, из какого бинарника его запустили: список юнитов и счётчики
// клиентов передаются в Options, поэтому та же панель обслуживает и полный
// pixie с PXE, и pixie-proxy без него.
package panel

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"pixie/internal/dataroot"
	"pixie/internal/portal"
	"pixie/internal/proxyx"
)

//go:embed panel.html
var panelPage []byte

//go:embed decoy.html
var decoyPage []byte

// Страницы разбиты по плейсхолдеру {{nonce}} один раз при старте: на каждый
// запрос остаётся только вставить свежий nonce между частями, без копирования
// всей страницы (в заглушке ~100 КБ base64-картинок).
var (
	panelPageParts = bytes.SplitN(panelPage, []byte("{{nonce}}"), 2)
	decoyPageParts = bytes.SplitN(decoyPage, []byte("{{nonce}}"), 2)
)

// cspNonce — случайный nonce для script-src (CSP3). Инлайновые скрипты панели
// и заглушки помечены им, поэтому 'unsafe-inline' в CSP не нужен: скрипт,
// который попытаются вставить в страницу, браузер не выполнит.
func cspNonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand на iOS/Android не падает; если всё же нет, отдаём
		// фиксированный nonce: страница продолжит работать, но это хуже,
		// чем 'unsafe-inline', только теоретически.
		return "0"
	}
	return base64.RawStdEncoding.EncodeToString(b[:])
}

// writeNoncePage пишет страницу, подставляя nonce в плейсхолдер {{nonce}}.
func writeNoncePage(w io.Writer, parts [][]byte, nonce string) {
	for i, part := range parts {
		if i > 0 {
			_, _ = io.WriteString(w, nonce)
		}
		_, _ = w.Write(part)
	}
}

// defaultPanelPath — адрес, по которому живёт панель. Порт публикуется
// Funnel'ом в интернет, поэтому обычный /panel/ открывал случайному гостю
// форму входа и сразу выдавал, что это чья-то админка. Теперь всё, кроме
// этого адреса, отдаёт заглушку.
const defaultPanelPath = "/panel/youthoughtitwasgone"

// normalizeBase приводит -panel-path к виду /a/b без хвостового слэша.
func normalizeBase(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return defaultPanelPath
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = strings.TrimRight(p, "/")
	if p == "" {
		return defaultPanelPath
	}
	return p
}

// Service — юнит launchd, которым управляет панель.
type Service struct {
	Label   string
	Name    string
	Desc    string
	Plist   string
	TCP     []int
	UDP     []int
	Logs    []string
	CanStop bool
}

// Client — живые клиентские соединения по имени экспорта.
type Client struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

// Options — всё, что панели нужно от хост-процесса.
type Options struct {
	IP            string // адрес телефона в статусе
	HTTPRoot      string // каталог boot-артефактов
	NFSRoot       string // зеркало /persist
	PanelToken    string // -panel-token
	PanelAuthPath string // -panel-auth
	PanelListen   string // -panel-listen: показываем в статусе как «наружу»
	SSHTunPath    string // -sshtun-config: конфиг SSH-выхода (etc/sshtun.json)
	WarpPath      string // -warp-config: конфиг WARP-выхода (etc/warpp.json; "" — Android, один файл)
	PortalPath    string // -portal-config: конфиг обратного туннеля (etc/portal.json)
	RunDir        string // снимки состояния компонентов: proxy.json, pxe.json
	PXE           bool   // есть ли в этой сборке PXE-компонент
	// LocalTrust — считать запросы с этой же машины (127.0.0.1/::1)
	// авторизованными. На Android так панель открывается из WebUI менеджера
	// KernelSU и из браузера на телефоне: пароль там не защита, а помеха.
	// На iOS и при доступе из LAN (другой адрес) пароль остаётся.
	LocalTrust bool
	Services   []Service
	// PanelPath — адрес панели ("/panel/youthoughtitwasgone"); все остальные
	// пути отдают заглушку. Пусто — defaultPanelPath.
	PanelPath     string
	ServiceSocket string                   // unix-сокет супервизора (Android; на iOS не используется)
	Logf          func(string) *log.Logger // логгер по имени сервиса
}

type Panel struct {
	opt   Options
	base  string
	log   func(string)
	token string
	auth  *panelAuth
	ctl   ServiceController
	mu    sync.Mutex
	cache persistStats
	stamp time.Time
	// egress-кэш панели: процесс прокси может не публиковать проверку выхода
	// (старый ssh-процесс), тогда панель сама раз в минуту пробит его SOCKS.
	egMu   sync.Mutex
	eg     map[string]proxyx.Egress
	egAt   map[string]time.Time
	egBusy map[string]bool
}

type portStatus struct {
	Port  int    `json:"port"`
	Proto string `json:"proto"`
	Open  bool   `json:"open"`
}

type serviceStatus struct {
	Label    string       `json:"label"`
	Name     string       `json:"name"`
	Desc     string       `json:"desc"`
	Loaded   bool         `json:"loaded"`
	State    string       `json:"state"`
	PID      int          `json:"pid"`
	Uptime   string       `json:"uptime"`
	LastExit int          `json:"last_exit"`
	CanStop  bool         `json:"can_stop"`
	Ports    []portStatus `json:"ports"`
	Clients  []Client     `json:"clients"`
	Logs     []string     `json:"logs"`
	Error    string       `json:"error,omitempty"`
}

type fileInfo struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	MTime string `json:"mtime"`
	Error string `json:"error,omitempty"`
}

type persistInfo struct {
	LastSync  string `json:"last_sync"`
	AgeSec    int64  `json:"age_sec"`
	ImageID   string `json:"image_id"`
	Files     int64  `json:"files"`
	Bytes     int64  `json:"bytes"`
	UpperTime string `json:"upper_mtime"`
	Error     string `json:"error,omitempty"`
}

type panelAuthInfo struct {
	Enabled  bool   `json:"enabled"`
	User     string `json:"user,omitempty"`
	TTLHours int    `json:"ttl_hours,omitempty"`
	Public   bool   `json:"public,omitempty"`
}

type statusReply struct {
	Now        string          `json:"now"`
	IP         string          `json:"ip"`
	Hostname   string          `json:"hostname"`
	Uptime     string          `json:"uptime"`
	PXE        bool            `json:"pxe"`
	ProxyAlive bool            `json:"proxy_alive"`
	ProxyAge   int64           `json:"proxy_age_sec"`
	Services   []serviceStatus `json:"services"`
	Persist    persistInfo     `json:"persist"`
	Artifacts  []fileInfo      `json:"artifacts"`
	Proxies    []proxyx.Status `json:"proxies"`
	TokenSet   bool            `json:"token_required"`
	Auth       panelAuthInfo   `json:"auth"`
	// Shell — есть ли встроенный терминал (iOS-сборка). На Android его нет,
	// и кнопка «~» в шапке не показывается.
	Shell bool `json:"shell,omitempty"`
}

// snapshotFresh — сколько снимок состояния считается актуальным. Компоненты
// пишут его раз в 2 секунды; всё, что старше, относится к уже остановленному
// процессу, и показывать это как «работает» нельзя.
const snapshotFresh = 10 * time.Second

// pxeSnap — то, что публикует процесс PXE (internal/pxe.Snapshot). Панель не
// линкует internal/pxe (иначе в неё попали бы NBD/NFS), поэтому читает JSON
// своей структурой.
type pxeSnap struct {
	At      string   `json:"at"`
	PID     int      `json:"pid"`
	Clients []Client `json:"clients"`
}

// New собирает панель. Options.Logf по умолчанию отбрасывает лог, чтобы
// пакет можно было использовать в тестах без файлов.
func New(o Options) *Panel {
	if o.Logf == nil {
		o.Logf = func(name string) *log.Logger {
			return log.New(io.Discard, "["+name+"] ", log.LstdFlags)
		}
	}
	p := &Panel{
		opt:   o,
		base:  normalizeBase(o.PanelPath),
		log:   func(s string) { o.Logf("panel").Print(s) },
		token: o.PanelToken,
		auth:  newPanelAuth(o.PanelAuthPath, func(s string, args ...any) { o.Logf("panel").Printf(s, args...) }),
		ctl:   newServiceController(o),
	}
	// Cookie живёт ровно на адресе панели: на заглушку и на чужие пути
	// браузер её не отправит.
	p.auth.setCookiePath(p.base)
	return p
}

// BasePath — адрес, по которому панель отдаёт интерфейс.
func (p *Panel) BasePath() string { return p.base }

func (p *Panel) services() []Service {
	return p.opt.Services
}

// AuthEnabled — включён ли вход по паролю (для предупреждений при старте).
func (p *Panel) AuthEnabled() bool {
	enabled, _, _ := p.auth.state()
	return enabled
}

// AuthLocked — панель закрыта, потому что panel-auth.json нет или он битый.
// Это не «пароль не задан»: без -panel-auth-setup войти нельзя.
func (p *Panel) AuthLocked() bool {
	p.auth.reload()
	return p.auth.isClosedConfig()
}

// SetupPassword — офлайн-режим -panel-auth-setup: читает user:password из in,
// пишет конфиг по path и выходит. Демону перезапуск не нужен: файл
// перечитывается по mtime.
func SetupPassword(path string, in io.Reader, out io.Writer) error {
	auth := newPanelAuth(path, func(s string, args ...any) {
		fmt.Fprintf(out, s+"\n", args...)
	})
	return auth.setupInteractive(in, out)
}

func (p *Panel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	nonce := cspNonce()
	p.securityHeaders(w, r, nonce)

	// Панель живёт только по своему адресу. Всё остальное — заглушка: порт
	// смотрит в интернет через Funnel, и по /panel/ не должно быть видно даже
	// формы входа.
	if r.URL.Path != p.base && !strings.HasPrefix(r.URL.Path, p.base+"/") {
		p.serveDecoy(w, r, nonce)
		return
	}

	// Маршруты ниже написаны для /panel/...; срезаем префикс, чтобы адрес
	// панели можно было менять, не редактируя каждый case:
	// base → /panel, base+"/" → /panel/, base+"/api/x" → /panel/api/x.
	sub := strings.TrimPrefix(r.URL.Path, p.base)
	r2 := r.Clone(r.Context())
	u := *r.URL
	u.Path = "/panel" + sub
	r2.URL = &u
	r = r2

	// Логин доступен всегда: иначе закрытую панель невозможно открыть.
	switch r.URL.Path {
	case "/panel/login", "/panel/api/login":
		p.handleLogin(w, r)
		return
	}
	if !p.allowed(w, r) {
		enabled, _, _ := p.auth.state()
		mode := "token"
		if enabled {
			mode = "password"
		}
		if strings.HasPrefix(r.URL.Path, "/panel/api/") {
			w.Header().Set("X-Panel-Auth", mode)
			writeJSONStatus(w, http.StatusUnauthorized, map[string]any{
				"error": "нужна авторизация",
			})
			return
		}
		if enabled {
			http.Redirect(w, r, p.base+"/login", http.StatusFound)
			return
		}
		// Включён только -panel-token: страницу отдаём, как и раньше, а API
		// попросит токен — иначе редирект на /panel/login зациклился бы.
	}

	switch {
	case r.URL.Path == "/panel" || r.URL.Path == "/panel/":
		if r.URL.Path == "/panel" {
			http.Redirect(w, r, p.base+"/", http.StatusMovedPermanently)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		writeNoncePage(w, panelPageParts, nonce)
	case r.URL.Path == "/panel/api/status":
		p.handleStatus(w, r)
	case r.URL.Path == "/panel/api/log":
		p.handleLog(w, r)
	case r.URL.Path == "/panel/api/action":
		p.handleAction(w, r)
	case r.URL.Path == "/panel/api/proxy":
		p.handleProxy(w, r)
	case r.URL.Path == "/panel/api/portal":
		p.handlePortal(w, r)
	case r.URL.Path == "/panel/api/proxy/action":
		p.handleProxyAction(w, r)
	case r.URL.Path == "/panel/api/proxy/warp/register":
		p.handleWarpRegister(w, r)
	case r.URL.Path == "/panel/api/auth":
		p.handleAuth(w, r)
	case r.URL.Path == "/panel/api/logout":
		p.handleLogout(w, r)
	case r.URL.Path == "/panel/api/shell/open":
		p.handleShellOpen(w, r)
	case r.URL.Path == "/panel/api/shell/read":
		p.handleShellRead(w, r)
	case r.URL.Path == "/panel/api/shell/input":
		p.handleShellInput(w, r)
	case r.URL.Path == "/panel/api/shell/close":
		p.handleShellClose(w, r)
	default:
		http.NotFound(w, r)
	}
}

// securityHeaders — панель наружу (Funnel, обратный прокси) не должна
// встраиваться в чужие страницы и подгружать что-либо со стороны.
//
// РСЃРєР»СЋС‡РµРЅРёРµ вЂ” trusted-loopback (Android): РїР°РЅРµР»СЊ РѕС‚РєСЂС‹РІР°СЋС‚ РІРЅСѓС‚СЂРё WebUI
// менеджера KernelSU, а тот держит модульную страницу на https://mui.kernelsu.org
// и грузит её в iframe. Поэтому с петли запрет на фреймы снимается, но не
// полностью: CSP frame-ancestors перечисляет только домены менеджера и саму
// панель, так что чужой сайт встроить её по-прежнему не может.
// serveDecoy отдаёт заглушку на всё, что не является адресом панели. Ответ
// выглядит как обычная страница (200), чтобы по коду и заголовкам нельзя было
// отличить её от настоящего сайта; ничего про панель в ней нет.
func (p *Panel) serveDecoy(w http.ResponseWriter, r *http.Request, nonce string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	writeNoncePage(w, decoyPageParts, nonce)
}

// DecoyHandler — только заглушка, без панели. Отдельный петлевой листенер
// публикуется через Funnel корнем: /vault и /dav уходят своим сервисам по
// длинному префиксу, всё остальное получает глаз. Так заглушка видна снаружи,
// а секретный адрес панели остаётся неопубликованным.
func (p *Panel) DecoyHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonce := cspNonce()
		p.securityHeaders(w, r, nonce)
		p.serveDecoy(w, r, nonce)
	})
}

func (p *Panel) securityHeaders(w http.ResponseWriter, r *http.Request, nonce string) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	frameAncestors := "frame-ancestors 'none'"
	if !p.loopbackTrusted(r) {
		h.Set("X-Frame-Options", "DENY")
	} else {
		frameAncestors = "frame-ancestors 'self' https://mui.kernelsu.org https://*.kernelsu.org https://*.kernelsu.com http://localhost:* http://127.0.0.1:*"
	}
	h.Set("Content-Security-Policy",
		"default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; "+
			"script-src 'nonce-"+nonce+"'; connect-src 'self'; form-action 'self'; "+
			"base-uri 'none'; "+frameAncestors)
}

// isLoopbackRequest — клиент пришёл с этой же машины.
//
// RemoteAddr — это адрес сокета, а не заголовок, поэтому подделать его снаружи
// нельзя. Смотрим только сам адрес: proxy-заголовки (X-Forwarded-For) тут не
// нужны — если панель спрятана за обратным прокси, запрос придёт с его адреса.
func isLoopbackRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// loopbackTrusted — LocalTrust включён и запрос пришёл с петли.
func (p *Panel) loopbackTrusted(r *http.Request) bool {
	return p.opt.LocalTrust && isLoopbackRequest(r)
}

// allowed — пускает либо по cookie-сессии, либо по -panel-token (он остаётся
// для скриптов), либо вообще всех, если пароль не задан и токена нет.
func (p *Panel) allowed(w http.ResponseWriter, r *http.Request) bool {
	// Петля — это владелец устройства: WebUI менеджера и браузер на телефоне.
	// Пароль защищает от чужих в LAN, а не от того, кто держит телефон в руках;
	// требовать его здесь — значит вводить пароль в каждом WebUI-фрейме.
	if p.loopbackTrusted(r) {
		return true
	}
	if p.token != "" {
		got := r.Header.Get("X-Panel-Token")
		if subtle.ConstantTimeCompare([]byte(got), []byte(p.token)) == 1 {
			return true
		}
	}
	enabled, _, ttl := p.auth.state()
	if !enabled {
		return p.token == ""
	}
	if _, left, ok := p.auth.sessionOK(r); ok {
		// Скользящая сессия: половина срока прошла — выдаём новый cookie.
		if left < time.Duration(ttl)*time.Hour/2 {
			_ = p.auth.setCookie(w, r)
		}
		return true
	}
	return false
}

// authorized — проверка на изменяющих запросах. После гейта в ServeHTTP она
// избыточна, но оставлена как второй барьер на случай нового маршрута.
func (p *Panel) authorized(r *http.Request) bool {
	if p.loopbackTrusted(r) {
		return true
	}
	if p.token != "" && subtle.ConstantTimeCompare(
		[]byte(r.Header.Get("X-Panel-Token")), []byte(p.token)) == 1 {
		return true
	}
	enabled, _, _ := p.auth.state()
	if !enabled {
		return p.token == ""
	}
	_, _, ok := p.auth.sessionOK(r)
	return ok
}

// panelCredsAutofill — в поля SOCKS попали логин и пароль самой панели.
//
// Браузер видит рядом «user» и «password» и подставляет сохранённую пару
// входа; если такое сохранить, на 1081/1082 включается авторизация с паролем,
// которого пользователь не знает. Сравниваем с паролем панели по хешу, а не
// с чем-то угаданным.
func (p *Panel) panelCredsAutofill(user, pass string) bool {
	if user == "" || pass == "" {
		return false
	}
	enabled, panelUser, _ := p.auth.state()
	if !enabled || user != panelUser {
		return false
	}
	return p.auth.checkPassword(user, pass)
}

// advertisedIP — адрес телефона для баннера и ссылок панели.
//
// iOS передаёт его флагом -ip и он не меняется. На Android флаг не задан:
// DetectIPv4 в момент старта возвращает пусто, если Wi-Fi ещё не ассоциировался
// (service.sh успевает раньше сети), а при переключении Wi-Fi/мобильной сети
// адрес меняется. Поэтому спрашиваем ядро на каждый /panel/api/status: это
// дешевле, чем показать в панели пустоту или вчерашний адрес.
func (p *Panel) advertisedIP() string {
	if p.opt.IP != "" {
		return p.opt.IP
	}
	return dataroot.DetectIPv4()
}

func (p *Panel) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	host, _ := os.Hostname()
	reply := statusReply{
		Now:      time.Now().Format(time.RFC3339Nano),
		IP:       p.advertisedIP(),
		Hostname: host,
		Uptime:   uptime(),
		PXE:      p.opt.PXE,
		TokenSet: p.token != "",
		Shell:    shellAvailable(),
	}
	// persist и артефакты — состояние PXE-модуля. В pixie-proxy их просто нет,
	// и обход зеркала /persist там был бы враньём, а не статусом.
	if p.opt.PXE {
		reply.Persist = p.persistInfo()
		reply.Artifacts = p.artifacts()
	}
	enabled, user, ttl := p.auth.state()
	reply.Auth = panelAuthInfo{Enabled: enabled, Public: p.opt.PanelListen != ""}
	if enabled {
		reply.Auth.User, reply.Auth.TTLHours = user, ttl
	}
	proxies, age := p.proxyStatus()
	reply.Proxies = proxies
	reply.ProxyAge = int64(age / time.Second)
	reply.ProxyAlive = age >= 0 && age < snapshotFresh
	for _, svc := range p.services() {
		reply.Services = append(reply.Services, p.status(svc))
	}
	writeJSON(w, reply)
}

// handleLogin обслуживает страницу входа и приём пароля.
//
//	GET  /panel/login      — форма (в т.ч. без JS)
//	POST /panel/api/login  — JSON или application/x-www-form-urlencoded
//
// Форма после успеха получает 303 на /panel/, fetch — {"ok":true} и cookie.
func (p *Panel) handleLogin(w http.ResponseWriter, r *http.Request) {
	enabled, _, _ := p.auth.state()

	if r.URL.Path == "/panel/login" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		// С петли вход и так не нужен: показывать форму — только путать.
		if p.loopbackTrusted(r) {
			http.Redirect(w, r, p.base+"/", http.StatusFound)
			return
		}
		if !enabled {
			http.Redirect(w, r, p.base+"/", http.StatusFound)
			return
		}
		if _, _, ok := p.auth.sessionOK(r); ok {
			http.Redirect(w, r, p.base+"/", http.StatusFound)
			return
		}
		page := string(loginPage)
		if r.URL.Query().Get("e") != "" {
			page = strings.Replace(page, "{{ERROR}}",
				"неверный пользователь или пароль", 1)
		} else {
			page = strings.Replace(page, "{{ERROR}}", "", 1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, page)
		return
	}

	// POST /panel/api/login
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !enabled {
		writeJSONStatus(w, http.StatusConflict, map[string]any{
			"error": "авторизация выключена (-panel-auth-setup или панель → Безопасность)",
		})
		return
	}

	key := clientKey(r)
	if wait := p.auth.locked(key); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]any{
			"error": "слишком много попыток, подождите " + wait.Round(time.Second).String(),
		})
		return
	}

	user, pass, form := loginCreds(r)
	if !p.auth.checkPassword(user, pass) {
		p.auth.fail(key)
		p.log("вход: неверный пароль (" + key + ")")
		if form {
			http.Redirect(w, r, p.base+"/login?e=1", http.StatusSeeOther)
			return
		}
		writeJSONStatus(w, http.StatusUnauthorized, map[string]any{
			"error": "неверный пользователь или пароль",
		})
		return
	}

	p.auth.succeed(key)
	if err := p.auth.setCookie(w, r); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	p.log("вход: ok (" + key + ")")
	if form {
		http.Redirect(w, r, p.base+"/", http.StatusSeeOther)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// loginCreds понимает и форму, и JSON — страницу входа можно использовать
// без JS (iOS Safari в приватном режиме, curl -d).
func loginCreds(r *http.Request) (user, pass string, form bool) {
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "application/json") {
		var req struct {
			User     string `json:"user"`
			Password string `json:"password"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
		return req.User, req.Password, false
	}
	if err := r.ParseForm(); err != nil {
		return "", "", true
	}
	return r.PostForm.Get("user"), r.PostForm.Get("password"), true
}

func (p *Panel) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	p.auth.clearCookie(w, r)
	p.log("выход")
	writeJSON(w, map[string]any{"ok": true})
}

// handleAuth — состояние и правка пароля из панели.
//
// GET  → {enabled,user,ttl_hours}
// POST → {enabled,user,password,current_password,ttl_hours}; пока пароль
//
//	задан, без current_password ничего не меняется.
func (p *Panel) handleAuth(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		enabled, user, ttl := p.auth.state()
		writeJSON(w, map[string]any{"enabled": enabled, "user": user, "ttl_hours": ttl})
	case http.MethodPost:
		var req struct {
			Enabled         bool   `json:"enabled"`
			User            string `json:"user"`
			Password        string `json:"password"`
			CurrentPassword string `json:"current_password"`
			TTLHours        int    `json:"ttl_hours"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
			http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := p.auth.configure(req.Enabled, req.User, req.Password,
			req.CurrentPassword, req.TTLHours); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		enabled, user, ttl := p.auth.state()
		if enabled {
			// Пароль мог смениться — выдаём свежую сессию этой вкладке.
			_ = p.auth.setCookie(w, r)
		} else {
			p.auth.clearCookie(w, r)
		}
		if enabled {
			p.log("безопасность: авторизация включена, user " + user)
		} else {
			p.log("безопасность: авторизация ВЫКЛЮЧЕНА")
		}
		writeJSON(w, map[string]any{"ok": true, "enabled": enabled,
			"user": user, "ttl_hours": ttl})
	default:
		http.Error(w, "GET/POST only", http.StatusMethodNotAllowed)
	}
}

func (p *Panel) status(svc Service) serviceStatus {
	st := serviceStatus{
		Label:   svc.Label,
		Name:    svc.Name,
		Desc:    svc.Desc,
		CanStop: svc.CanStop,
		Logs:    svc.Logs,
	}
	cs, err := p.ctl.Status(svc)
	if err != nil {
		st.Error = cs.Err
		if st.Error == "" {
			st.Error = "состояние недоступно: " + shortErr(err)
		}
	} else {
		st.Loaded = cs.Loaded
		st.State = cs.State
		st.PID = cs.PID
		st.LastExit = cs.LastExit
		st.Uptime = cs.Uptime
		st.Error = cs.Err
	}
	for _, port := range svc.TCP {
		st.Ports = append(st.Ports, portStatus{Port: port, Proto: "tcp", Open: st.Loaded && tcpBusy(port)})
	}
	for _, port := range svc.UDP {
		st.Ports = append(st.Ports, portStatus{Port: port, Proto: "udp", Open: st.Loaded && udpBusy(port)})
	}
	st.Clients = p.clientsFor(svc.Name)
	return st
}

// clientsFor отдаёт счётчики живых соединений: у NBD это rootfs клиента,
// у NFS — /persist. Перезапуск процесса рвёт и то, и другое. Счётчики живут в
// процессе PXE, поэтому панель читает его снимок, а не память.
func (p *Panel) clientsFor(name string) []Client {
	if name != "pxe" {
		return nil
	}
	snap, age := p.pxeStatus()
	if !fresh(age) {
		return nil
	}
	return snap.Clients
}

func (p *Panel) liveClients() (int64, []Client) {
	var total int64
	list := p.clientsFor("pxe")
	for _, c := range list {
		total += c.Count
	}
	return total, list
}

func (p *Panel) handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !p.authorized(r) {
		http.Error(w, "bad token", http.StatusForbidden)
		return
	}
	var req struct {
		Service string `json:"service"`
		Action  string `json:"action"`
		Force   bool   `json:"force"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	var svc *Service
	for _, s := range p.services() {
		if s.Label == req.Service || s.Name == req.Service {
			s := s
			svc = &s
			break
		}
	}
	if svc == nil {
		http.Error(w, "unknown service", http.StatusNotFound)
		return
	}
	switch req.Action {
	case "start", "stop", "restart":
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
		return
	}
	if req.Action == "stop" && !svc.CanStop {
		http.Error(w, "этот юнит можно только перезапускать", http.StatusForbidden)
		return
	}

	// Перезапуск PXE-процесса рвёт NBD-экспорты (это rootfs запущенного клиента)
	// и NFS-хендлы /persist: работающая VM получит EIO и её придётся грузить
	// заново. Поэтому при живых клиентах нужен явный force.
	if req.Action == "restart" && svc.Name == "pxe" {
		live, list := p.liveClients()
		if live > 0 && !req.Force {
			writeJSONStatus(w, http.StatusConflict, map[string]any{
				"ok":      false,
				"error":   "есть подключённые клиенты: перезапуск оборвёт их NBD-rootfs и NFS",
				"clients": list,
			})
			return
		}
	}

	// Перезапуск ssh-юнита рвёт SOCKS5/HTTP-туннели пользователя. Условие:
	// не трогать, пока есть активные клиенты или идёт трафик.
	if req.Action == "restart" && svc.Name == "proxy" && !req.Force {
		if list, traffic := p.proxyBusy(); len(list) > 0 || traffic > 0 {
			writeJSONStatus(w, http.StatusConflict, map[string]any{
				"ok":      false,
				"error":   busyText(list, traffic),
				"clients": list,
				"traffic": traffic,
			})
			return
		}
	}

	// Перезапуск pixie рвёт текущее HTTP-соединение, поэтому отвечаем заранее,
	// а команду выполняем чуть позже: браузер успеет получить 200 и начнёт
	// опрашивать статус, пока процесс поднимается.
	selfRestart := req.Action == "restart" && svc.Name == "pixie"
	if selfRestart {
		writeJSON(w, map[string]any{"ok": true, "queued": true, "service": svc.Name, "action": req.Action})
		go func() {
			time.Sleep(400 * time.Millisecond)
			if _, err := p.runAction(*svc, req.Action); err != nil {
				p.log("restart pixie failed: " + err.Error())
			}
		}()
		return
	}

	before := p.status(*svc)
	out, err := p.runAction(*svc, req.Action)
	// launchd применяет изменение асинхронно; даём ему момент на смену PID.
	time.Sleep(700 * time.Millisecond)
	after := p.status(*svc)
	resp := map[string]any{
		"ok":        err == nil,
		"service":   svc.Name,
		"action":    req.Action,
		"output":    strings.TrimSpace(out),
		"before":    before.State,
		"after":     after.State,
		"pid":       after.PID,
		"uptime":    after.Uptime,
		"last_exit": after.LastExit,
	}
	if err != nil {
		resp["error"] = err.Error()
		p.log(req.Action + " " + svc.Name + ": " + err.Error())
	} else {
		p.log(req.Action + " " + svc.Name + ": " + before.State + " -> " + after.State)
	}
	writeJSON(w, resp)
}

// runAction — «сделай start/stop/restart с юнитом». Кто именно это исполняет
// (launchd на iOS, супервизор на Android) решает ServiceController.
func (p *Panel) runAction(svc Service, action string) (string, error) {
	switch action {
	case "start":
		return p.ctl.Start(svc)
	case "stop":
		return p.ctl.Stop(svc)
	case "restart":
		return p.ctl.Restart(svc)
	}
	return "", fmt.Errorf("unknown action %q", action)
}

type proxyReply struct {
	Config proxyx.Config   `json:"config"`
	Status []proxyx.Status `json:"status"`
	Path   string          `json:"path"`
	Alive  bool            `json:"alive"`
	AgeSec int64           `json:"age_sec"`
}

// runPath — файл снимка компонента в -run-dir (sshtun.json, warpp.json, pxe.json).
func (p *Panel) runPath(name string) string {
	dir := p.opt.RunDir
	if dir == "" {
		dir = "/var/mobile/pixie/run"
	}
	return filepath.Join(dir, name+".json")
}

// proxyStatus читает снимки обоих процессов: ssh живёт в pixie-sshtun,
// warp — в pixie-warpp (на Android оба — в pixie-proxy, один снимок).
// Возраст -1 означает «снимков нет»: процессы не запускались или ещё не
// успели опубликовать состояние.
//
// Alive выставляется каждой записи отдельно: один процесс может быть жив,
// пока второй лежит, и панель не должна врать про оба сразу.
// proxyCounters — суммарные байты снимка ssh-процесса и момент снимка.
type proxyCounters struct {
	at    string
	bytes uint64
}

func (p *Panel) proxyCounters() (proxyCounters, bool) {
	snap, age, err := proxyx.ReadSnapshot(p.runPath(p.sshSnap()))
	if err != nil || !fresh(age) {
		return proxyCounters{}, false
	}
	c := proxyCounters{at: snap.At}
	for _, st := range snap.Proxies {
		c.bytes += st.BytesUp + st.BytesDown
		if st.HTTP != nil {
			c.bytes += st.HTTP.BytesUp + st.HTTP.BytesDown
		}
	}
	return c, true
}

// proxyBusy отвечает, безопасно ли перезапускать ssh-юнит: активные клиенты
// и трафик за ~2 секунды (снимок пишется раз в 2 с). Перезапуск этого юнита —
// единственное место, где рвётся SSH-туннель пользователя, поэтому панель
// отказывается делать это «на ходу» без явного force.
func (p *Panel) proxyBusy() (list []map[string]any, traffic uint64) {
	snap, age, err := proxyx.ReadSnapshot(p.runPath(p.sshSnap()))
	if err != nil || !fresh(age) {
		return nil, 0
	}
	for _, st := range snap.Proxies {
		if st.Active > 0 {
			list = append(list, map[string]any{"name": st.Name, "count": st.Active})
		}
		if st.HTTP != nil && st.HTTP.Active > 0 {
			list = append(list, map[string]any{"name": st.Name + "/http", "count": st.HTTP.Active})
		}
	}
	first, ok := p.proxyCounters()
	if !ok {
		return list, 0
	}
	time.Sleep(2200 * time.Millisecond)
	second, ok := p.proxyCounters()
	if !ok || second.at == first.at || second.bytes < first.bytes {
		return list, 0
	}
	return list, second.bytes - first.bytes
}

// busyText — короткое объяснение отказа перезапуска ssh-юнита.
func busyText(list []map[string]any, traffic uint64) string {
	var n int64
	for _, c := range list {
		if v, ok := c["count"].(int64); ok {
			n += v
		}
	}
	msg := "ssh-прокси занят"
	if n > 0 {
		msg += fmt.Sprintf(": активных соединений %d", n)
	}
	if traffic > 0 {
		msg += fmt.Sprintf(", за 2 с прошло %d байт", traffic)
	}
	return msg + " — перезапуск оборвёт сессию"
}

func (p *Panel) proxyStatus() ([]proxyx.Status, time.Duration) {
	// На iOS каждый выход публикует свой снимок: run/sshtun.json и
	// run/warpp.json. На Android оба выхода живут в одном процессе и одном
	// снимке run/proxy.json.
	names := []string{"sshtun", "warpp"}
	if p.opt.WarpPath == "" {
		names = []string{"proxy"}
	}

	var out []proxyx.Status
	newest := time.Duration(-1)
	for _, name := range names {
		snap, age, err := proxyx.ReadSnapshot(p.runPath(name))
		if err != nil {
			continue
		}
		alive := fresh(age)
		for _, st := range snap.Proxies {
			st.Alive = alive
			out = append(out, st)
		}
		if alive && (newest < 0 || age < newest) {
			newest = age
		}
	}
	return out, newest
}

// sshSnap — имя снимка SSH-выхода: на iOS его пишет pixie-sshtun,
// на Android — совмещённый pixie-proxy.
func (p *Panel) sshSnap() string {
	if p.opt.WarpPath == "" {
		return "proxy"
	}
	return "sshtun"
}

// cachedEgress отдаёт последний результат проверки выхода и запускает новую
// в фоне, если он старше минуты. Так проверка не тормозит /panel/api/status,
// который UI опрашивает каждые 5 с.
func (p *Panel) cachedEgress(name string, cfg proxyx.EgressConfig) (proxyx.Egress, bool) {
	p.egMu.Lock()
	if p.eg == nil {
		p.eg = make(map[string]proxyx.Egress)
		p.egAt = make(map[string]time.Time)
		p.egBusy = make(map[string]bool)
	}
	res, have := p.eg[name]
	stale := !have || time.Since(p.egAt[name]) >= 60*time.Second
	if stale && !p.egBusy[name] {
		p.egBusy[name] = true
		listen, user, pass := cfg.Listen, cfg.User, cfg.Password
		go func() {
			r := proxyx.ProbeEgress(listen, user, pass, 8*time.Second)
			r.At = time.Now().UTC().Format(time.RFC3339)
			p.egMu.Lock()
			prev, had := p.eg[name]
			p.eg[name] = r
			p.egAt[name] = time.Now()
			p.egBusy[name] = false
			p.egMu.Unlock()
			if !had || prev.OK != r.OK || (r.Error != "" && r.Error != prev.Error) {
				if r.OK {
					p.log(fmt.Sprintf("proxy %s: выход в сеть есть (%s, %d мс)", name, r.ExitIP, r.Ms))
				} else {
					p.log(fmt.Sprintf("proxy %s: выхода в сеть нет: %s", name, r.Error))
				}
			}
		}()
	}
	p.egMu.Unlock()
	return res, have
}

// pxeStatus — снимок PXE-процесса: там только счётчики клиентов, всё
// остальное (порты, артефакты, persist) панель читает сама.
func (p *Panel) pxeStatus() (pxeSnap, time.Duration) {
	var snap pxeSnap
	dir := p.opt.RunDir
	if dir == "" {
		dir = "/var/mobile/pixie/run"
	}
	b, err := os.ReadFile(filepath.Join(dir, "pxe.json"))
	if err != nil {
		return snap, -1
	}
	if err := json.Unmarshal(b, &snap); err != nil {
		return snap, -1
	}
	age := time.Duration(-1)
	if t, err := time.Parse(time.RFC3339Nano, snap.At); err == nil {
		age = time.Since(t)
	}
	return snap, age
}

// fresh сообщает, что снимок достаточно свежий, чтобы ему верить.
func fresh(age time.Duration) bool { return age >= 0 && age < snapshotFresh }

func (p *Panel) proxyReply() proxyReply {
	cfg := proxyx.ReadTunnels(p.opt.SSHTunPath, p.opt.WarpPath)
	out := proxyReply{Path: p.opt.SSHTunPath}
	out.Config = proxyx.MaskConfig(cfg)
	status, age := p.proxyStatus()
	// Egress из снимка процесса точнее (проверка идёт изнутри него). Для
	// процессов, которые его не публикуют, панель пробит SOCKS сама и
	// покажет последний результат из кэша.
	for i := range status {
		st := &status[i]
		if st.Egress != nil || !st.Enabled {
			continue
		}
		ecfg, ok := egress(cfg, st.Name)
		if !ok {
			continue
		}
		if r, ok := p.cachedEgress(st.Name, ecfg); ok {
			res := r
			st.Egress = &res
		}
	}
	out.Status = status
	out.Alive = fresh(age)
	if age >= 0 {
		out.AgeSec = int64(age / time.Second)
	}
	return out
}

// egress по имени листенера из конфига на диске (с настоящими секретами —
// они нужны, чтобы пройти авторизацию SOCKS5 при проверке туннеля).
func egress(cfg proxyx.Config, name string) (proxyx.EgressConfig, bool) {
	switch name {
	case "ssh":
		return cfg.SSH, true
	case "warp":
		return cfg.WARP, true
	}
	return proxyx.EgressConfig{}, false
}

// handleProxy — GET отдаёт конфиг (секреты замаскированы) и статус, POST
// сохраняет конфиг. Процесс прокси перечитывает файл сам и перезапускает только
// изменившийся листенер, поэтому панель его не трогает и NBD/NFS не страдают.
func (p *Panel) handleProxy(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, p.proxyReply())
	case http.MethodPost, http.MethodPut:
		if !p.authorized(r) {
			http.Error(w, "bad token", http.StatusForbidden)
			return
		}
		var req struct {
			Config proxyx.Config `json:"config"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
			http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
			return
		}
		// Браузер мог подставить в поля SOCKS свою же пару входа в панель.
		// Сохранять её нельзя: включится auth с неизвестным паролем.
		cfg := req.Config
		if p.panelCredsAutofill(cfg.SSH.User, cfg.SSH.Password) ||
			p.panelCredsAutofill(cfg.WARP.User, cfg.WARP.Password) {
			p.log("proxy: в полях SOCKS креды панели (автозаполнение браузера) — сохранение отклонено")
			http.Error(w, "в поле socks pass оказался пароль панели (автозаполнение браузера) — очистите поле и сохраните", http.StatusBadRequest)
			return
		}
		if err := proxyx.SaveTunnels(p.opt.SSHTunPath, p.opt.WarpPath, cfg); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		p.log("proxy: конфиг сохранён; процесс применит его сам")
		writeJSON(w, p.proxyReply())
	default:
		http.Error(w, "GET/POST only", http.StatusMethodNotAllowed)
	}
}

// handlePortal — настройки обратного SSH-туннеля (etc/portal.json).
// GET отдаёт конфиг (пароль SOCKS маскирован) и текущее состояние демона
// (run/portal.json: ссылка, connected), POST сохраняет атомарно; сам
// pixie-portal перечитывает файл по mtime и рвёт сессию для применения.
func (p *Panel) handlePortal(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, p.portalReply())
	case http.MethodPost, http.MethodPut:
		if !p.authorized(r) {
			http.Error(w, "bad token", http.StatusForbidden)
			return
		}
		var req struct {
			Config portal.Config `json:"config"`
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
		if err != nil {
			http.Error(w, "bad body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
			return
		}
		// Какие поля формы вообще пришли: пустая строка в link_* — это
		// осознанное «выключить», а отсутствие поля — «не менять».
		var probe struct {
			Config map[string]json.RawMessage `json:"config"`
		}
		_ = json.Unmarshal(body, &probe)
		sent := func(k string) bool { _, ok := probe.Config[k]; return ok }
		// «••••••» из формы означает «не менять»: подставляем прежний пароль.
		old, _ := portal.Load(p.opt.PortalPath)
		if req.Config.SocksPass == "••••••" {
			req.Config.SocksPass = old.SocksPass
		}
		if req.Config.AuthPass == "••••••" {
			req.Config.AuthPass = old.AuthPass
		}
		if p.panelCredsAutofill(req.Config.AuthUser, req.Config.AuthPass) ||
			p.panelCredsAutofill(req.Config.SocksUser, req.Config.SocksPass) {
			p.log("portal: в полях SOCKS креды панели (автозаполнение браузера) — сохранение отклонено")
			http.Error(w, "в поле пароля оказался пароль панели (автозаполнение браузера) — введите другой пароль", http.StatusBadRequest)
			return
		}
		// Без листенера пара user/pass не нужна: иначе «выключил внешний
		// SOCKS» оставлял бы в файле секрет, который потом вернулся бы в auth.
		if strings.TrimSpace(req.Config.AuthListen) == "" {
			req.Config.AuthUser = ""
			req.Config.AuthPass = ""
		}
		// url_file в форме нет, а POST заменяет конфиг целиком: без этого
		// сохранение из панели стирало путь, демон переставал писать
		// run/portal.url и бот не узнавал новую ссылку. Пусто — «как было»,
		// иначе — обычное место снимка в RunDir.
		if strings.TrimSpace(req.Config.URLFile) == "" {
			req.Config.URLFile = strings.TrimSpace(old.URLFile)
			if req.Config.URLFile == "" && p.opt.RunDir != "" {
				req.Config.URLFile = filepath.Join(p.opt.RunDir, "portal.url")
			}
		}
		// link_listen/link_path/link_public_base в старой форме отсутствовали:
		// POST заменяет конфиг целиком, поэтому без полей сохраняем прежние
		// значения — иначе сохранение из панели выключало бы листенер ссылки.
		if !sent("link_listen") {
			req.Config.LinkListen = old.LinkListen
		}
		if !sent("link_path") {
			req.Config.LinkPath = old.LinkPath
		}
		if !sent("link_public_base") {
			req.Config.LinkPublicBase = old.LinkPublicBase
		}
		req.Config.LinkListen = strings.TrimSpace(req.Config.LinkListen)
		req.Config.LinkPath = strings.TrimSpace(req.Config.LinkPath)
		req.Config.LinkPublicBase = strings.TrimSpace(req.Config.LinkPublicBase)
		if err := req.Config.Validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := portal.Save(p.opt.PortalPath, req.Config); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		p.log("portal: конфиг сохранён; демон применит его сам")
		writeJSON(w, p.portalReply())
	default:
		http.Error(w, "GET/POST only", http.StatusMethodNotAllowed)
	}
}

// portalReply — конфиг с маскированным секретом + снимок состояния.
func (p *Panel) portalReply() map[string]any {
	cfg, err := portal.Load(p.opt.PortalPath)
	if err != nil {
		cfg = portal.Config{Port: 22, RotateMinutes: 120}
	}
	if cfg.SocksPass != "" {
		cfg.SocksPass = "••••••"
	}
	if cfg.AuthPass != "" {
		cfg.AuthPass = "••••••"
	}
	state := map[string]any{}
	if b, err := os.ReadFile(filepath.Join(p.opt.RunDir, "portal.json")); err == nil {
		_ = json.Unmarshal(b, &state)
	}
	return map[string]any{
		"config":   cfg,
		"state":    state,
		"link_url": cfg.LinkURL(),
		"path":     p.opt.PortalPath,
	}
}

// handleProxyAction — проверка выхода и перезапуск процесса прокси.
//
// Перезапуска одного листенера здесь больше нет: листенеры живут в чужом
// процессе, и честный путь — перезапустить юнит целиком (кнопка это и делает).
func (p *Panel) handleProxyAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !p.authorized(r) {
		http.Error(w, "bad token", http.StatusForbidden)
		return
	}
	var req struct {
		Name   string `json:"name"`
		Action string `json:"action"`
		Target string `json:"target"`
		Force  bool   `json:"force"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	switch req.Action {
	case "restart":
		// На iOS у каждого выхода свой юнит; на Android оба живут в одном
		// pixie-proxy. Имена листенеров в UI — ssh/warp, имена юнитов — sshtun/warpp.
		unit := "proxy"
		if p.opt.WarpPath != "" {
			unit = "sshtun"
			if req.Name == "warp" {
				unit = "warpp"
			}
		}
		svc, ok := p.serviceByName(unit)
		if !ok {
			http.Error(w, "юнит прокси не найден в списке служб", http.StatusNotFound)
			return
		}
		// ssh-юнит не трогаем, пока через него идут клиенты или трафик.
		if (unit == "proxy" || unit == "sshtun") && !req.Force {
			if list, traffic := p.proxyBusy(); len(list) > 0 || traffic > 0 {
				writeJSONStatus(w, http.StatusConflict, map[string]any{
					"ok":      false,
					"error":   busyText(list, traffic),
					"clients": list,
					"traffic": traffic,
				})
				return
			}
		}
		out, err := p.runAction(svc, "restart")
		status, age := p.proxyStatus()
		resp := map[string]any{"ok": err == nil, "name": req.Name,
			"output": strings.TrimSpace(out), "status": status, "alive": fresh(age)}
		if err != nil {
			resp["error"] = err.Error()
			p.log("proxy: перезапуск юнита: " + err.Error())
		} else {
			p.log("proxy: юнит " + svc.Label + " перезапущен")
		}
		writeJSON(w, resp)
	case "test":
		target := req.Target
		if target == "" {
			target = "example.com:443"
		}
		elapsed, err := p.proxyTest(req.Name, target)
		resp := map[string]any{
			"ok":     err == nil,
			"name":   req.Name,
			"target": target,
			"ms":     elapsed.Milliseconds(),
		}
		if err != nil {
			resp["error"] = err.Error()
			p.log("proxy " + req.Name + " test " + target + ": " + err.Error())
		} else {
			p.log("proxy " + req.Name + " test " + target + ": ok " +
				elapsed.Round(time.Millisecond).String())
		}
		writeJSON(w, resp)
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
	}
}

// proxyTest проверяет выход снаружи: «direct» — обычный dial, остальные — один
// CONNECT в SOCKS5-порт соответствующего листенера.
func (p *Panel) proxyTest(name, target string) (time.Duration, error) {
	if name == "direct" {
		started := time.Now()
		c, err := (&net.Dialer{Timeout: 10 * time.Second}).Dial("tcp", target)
		if err != nil {
			return time.Since(started), err
		}
		_ = c.Close()
		return time.Since(started), nil
	}
	ecfg, ok := egress(proxyx.ReadTunnels(p.opt.SSHTunPath, p.opt.WarpPath), name)
	if !ok {
		return 0, fmt.Errorf("неизвестный прокси %q", name)
	}
	if !ecfg.Enabled {
		return 0, fmt.Errorf("%s: листенер выключен в конфиге", name)
	}
	return proxyx.Probe(ecfg.Listen, ecfg.User, ecfg.Password, target, 20*time.Second)
}

// serviceByName ищет юнит по короткому имени (pxe, proxy, tg-ws, panel).
func (p *Panel) serviceByName(name string) (Service, bool) {
	for _, s := range p.services() {
		if s.Name == name {
			return s, true
		}
	}
	return Service{}, false
}

// handleWarpRegister создаёт новый аккаунт WARP с MASQUE-ключом и возвращает
// его JSON — панель подставит его в поле аккаунта, сохранять не обязательно.
func (p *Panel) handleWarpRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !p.authorized(r) {
		http.Error(w, "bad token", http.StatusForbidden)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
	// С iPhone прямой api.cloudflareclient.com недоступен, поэтому регистрация
	// идёт через свой же SSH-выход (см. proxyx.RegisterWarpAccount).
	cfg := proxyx.ReadTunnels(p.opt.SSHTunPath, p.opt.WarpPath)
	acc, route, err := proxyx.RegisterWarpAccount(req.Name, cfg.SSH)
	if err != nil {
		p.log("warp register: " + err.Error())
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	raw, err := json.MarshalIndent(acc, "", "  ")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	p.log("warp register: аккаунт создан " + route + " (id " + acc.ID + ")")
	writeJSON(w, map[string]any{
		"ok":      true,
		"id":      acc.ID,
		"ipv4":    acc.IPv4,
		"account": string(raw),
	})
}

func (p *Panel) handleLog(w http.ResponseWriter, r *http.Request) {
	svc := r.URL.Query().Get("svc")
	lines := 200
	if n, err := strconv.Atoi(r.URL.Query().Get("lines")); err == nil && n > 0 && n <= 2000 {
		lines = n
	}
	var paths []string
	for _, s := range p.services() {
		if s.Name == svc || s.Label == svc {
			paths = s.Logs
		}
	}
	if len(paths) == 0 {
		http.Error(w, "unknown service", http.StatusNotFound)
		return
	}
	var b strings.Builder
	for _, path := range paths {
		b.WriteString(tailFile(path, lines))
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

func (p *Panel) artifacts() []fileInfo {
	names := []string{"boot.ipxe", "vmlinuz-xubuntu", "initrd-nfs.img", "nfs-client.tar.gz"}
	var out []fileInfo
	for _, name := range names {
		fi := fileInfo{Name: name}
		st, err := os.Stat(filepath.Join(p.opt.HTTPRoot, name))
		if err != nil {
			fi.Error = "нет файла"
		} else {
			fi.Size = st.Size()
			fi.MTime = st.ModTime().UTC().Format(time.RFC3339)
		}
		out = append(out, fi)
	}
	return out
}

type persistStats struct {
	files int64
	bytes int64
}

func (p *Panel) persistInfo() persistInfo {
	root := p.opt.NFSRoot
	info := persistInfo{}
	if b, err := os.ReadFile(filepath.Join(root, "meta", "last-sync")); err == nil {
		info.LastSync = strings.TrimSpace(string(b))
		// Клиент пишет `date +%FT%T` без зоны (гость живёт в UTC), поэтому
		// кроме RFC3339 нужен layout без смещения — иначе age всегда 0.
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05"} {
			if t, err := time.Parse(layout, info.LastSync); err == nil {
				info.AgeSec = int64(time.Since(t).Seconds())
				break
			}
		}
	} else {
		info.Error = "meta/last-sync: " + shortErr(err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "meta", "image-id")); err == nil {
		info.ImageID = strings.TrimSpace(string(b))
	}
	if st, err := os.Stat(filepath.Join(root, "upper")); err == nil {
		info.UpperTime = st.ModTime().UTC().Format(time.RFC3339)
	}

	// Обход зеркала (~6k файлов) стоит ~0.5 c — кэшируем на полминуты.
	p.mu.Lock()
	if time.Since(p.stamp) < 30*time.Second {
		info.Files, info.Bytes = p.cache.files, p.cache.bytes
		p.mu.Unlock()
		return info
	}
	p.mu.Unlock()

	var st persistStats
	deadline := time.Now().Add(3 * time.Second)
	_ = filepath.WalkDir(filepath.Join(root, "upper"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // iOS не даёт читать часть 0700-каталогов — не ошибка панели
		}
		if time.Now().After(deadline) {
			return filepath.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			st.files++
			st.bytes += fi.Size()
		}
		return nil
	})
	p.mu.Lock()
	p.cache, p.stamp = st, time.Now()
	p.mu.Unlock()
	info.Files, info.Bytes = st.files, st.bytes
	return info
}

// tcpBusy отвечает «порт занят», пробуя bind: если bind удался, слушателя нет.
// Это дешевле dial (нет соединений и записей в логе allowListener у NFS/NBD,
// который отклоняет 127.0.0.1 как «вне allow list»).
func tcpBusy(port int) bool {
	l, err := net.Listen("tcp4", ":"+strconv.Itoa(port))
	if err != nil {
		return true
	}
	_ = l.Close()
	return false
}

// udpBusy отвечает «порт занят» — то есть кто-то (pixie) на нём слушает.
func udpBusy(port int) bool {
	c, err := net.ListenPacket("udp4", ":"+strconv.Itoa(port))
	if err != nil {
		return true
	}
	_ = c.Close()
	return false
}

func tailFile(path string, lines int) string {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Sprintf("== %s: %v\n", path, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fmt.Sprintf("== %s: %v\n", path, err)
	}
	const chunk = 64 << 10
	off := st.Size() - chunk
	if off < 0 {
		off = 0
	}
	if _, err := f.Seek(off, 0); err != nil {
		return fmt.Sprintf("== %s: %v\n", path, err)
	}
	buf := make([]byte, st.Size()-off)
	n, _ := f.Read(buf)
	buf = buf[:n]
	all := strings.Split(strings.TrimRight(string(buf), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	// обрезаем возможную половину строки в начале
	if off > 0 && len(all) > 0 {
		all = all[1:]
	}
	var b strings.Builder
	b.WriteString("== " + path + "\n")
	b.WriteString(strings.Join(all, "\n"))
	b.WriteString("\n")
	return b.String()
}

func shortErr(err error) string {
	if err == nil {
		return ""
	}
	if pe, ok := err.(*os.PathError); ok {
		return pe.Err.Error()
	}
	return err.Error()
}

func writeJSON(w http.ResponseWriter, v any) {
	writeJSONStatus(w, http.StatusOK, v)
}

func writeJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

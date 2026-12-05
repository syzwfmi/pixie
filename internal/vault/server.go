package vault

// server.go — HTTP-часть. Внутри приложения все пути от корня («/n/…»); снаружи
// vault может жить под префиксом (/vault в Funnel-конфиге, если префикс не
// срезается, или прямой доступ в LAN), поэтому префикс ищется в каждом запросе
// и подставляется во все ссылки. Так один и тот же процесс отвечает и на
// https://…/vault/, и на http://192.168.1.10:8090/ без правки конфига.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config — содержимое etc/vault.json.
type Config struct {
	Listen string `json:"listen"`
	Root   string `json:"root"`
	User   string `json:"user"`
	Hash   string `json:"hash"`   // bcrypt
	Secret string `json:"secret"` // подпись cookie
	// TTLHours — срок жизни входа; 0 — 30 дней.
	TTLHours int    `json:"ttl_hours,omitempty"`
	Title    string `json:"title,omitempty"`
	// Base — префикс, под которым vault опубликован снаружи (например /vault).
	// По нему строятся все ссылки; запросы принимаются и с ним, и без него —
	// Funnel срезает префикс, а прямой доступ в LAN приходит без него.
	Base string `json:"base,omitempty"`
	// UID/GID — владелец созданных файлов; nil — не менять (демон от root).
	UID *int `json:"uid,omitempty"`
	GID *int `json:"gid,omitempty"`
	// ReadOnly выключает правку: остаётся просмотр.
	ReadOnly bool `json:"read_only,omitempty"`
	// Guest разрешает вход «гостем»: чтение без права править или удалять.
	Guest bool `json:"guest,omitempty"`
	// EditorUser/EditorHash — ограниченный аккаунт: правит и удаляет в
	// корзину, но не чистит её и не восстанавливает. Пусто — выключен.
	EditorUser string `json:"editor_user,omitempty"`
	EditorHash string `json:"editor_hash,omitempty"`
	// EditorTTLHours — срок жизни сессии редактора; 0 — как у владельца.
	EditorTTLHours int `json:"editor_ttl_hours,omitempty"`
	// SyncTrigger — путь к файлу-триггеру мгновенной синхронизации. После
	// каждого успешного сохранения vault трогает файл; launchd-наблюдатель
	// замечает и запускает sync.sh. Пусто — синк только по расписанию.
	// (Exec из vault-сервера на iOS рушит процесс: fork в песочнице
	// запрещён, проверено краш-дампом — поэтому синк запускается снаружи.)
	SyncTrigger string `json:"sync_trigger,omitempty"`
	// DAV — WebDAV для Obsidian (отдельный слушатель, см. dav.go).
	DAV *DAVConfig `json:"dav,omitempty"`
	// ThemeFile — где хранить темы аккаунтов (см. theme.go). В vault.json не
	// пишется: путь вычисляется от самого конфига при запуске.
	ThemeFile string `json:"-"`
}

// Server — веб-vault.
type Server struct {
	cfg      Config
	v        *Vault
	renderer *Renderer
	auth     *Auth
	dav      http.Handler
	themes   *themeStore
	version  string
	logf     func(string, ...any)
	tpl      *template.Template
	mux      *http.ServeMux
}

type baseKey struct{}

// nonceKey — nonce для CSP в контексте запроса.
type nonceKey struct{}

// newNonce — 16 случайных байт в base64: политика разрешает инлайновые
// <script> только с этим значением. Если rand недоступен (не должно быть),
// отдаём пустую строку — тогда браузер просто не исполнит инлайн-скрипты,
// но и заголовок с битым nonce не появится.
func newNonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return base64.RawStdEncoding.EncodeToString(b[:])
}

// touchTrigger оповещает демон-наблюдатель о новой записи: после успешного
// сохранения, чекбокса, удаления/восстановления, перемещения. Запись в
// существующий файл не требует fork — launchd-наблюдатель сравнивает mtime
// триггера со своей меткой и запускает sync.sh.
func (s *Server) touchTrigger() {
	if s.cfg.SyncTrigger == "" {
		return
	}
	if err := os.WriteFile(s.cfg.SyncTrigger, []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), 0o644); err != nil {
		s.logf("sync: триггер не записан: %v", err)
		return
	}
	// Файл от root неудобен ssh-touch'ам ПК/Android (они под mobile) —
	// сбрасываем владельца, чтобы любой источник триггера мог его трогать.
	os.Chown(s.cfg.SyncTrigger, 501, 501)
}

// NewServer собирает сервер. Без пароля не стартует: наружу смотрит Funnel.
func NewServer(cfg Config, version string, logf func(string, ...any)) (*Server, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if strings.TrimSpace(cfg.Root) == "" {
		return nil, errors.New("не задан root (папка заметок)")
	}
	v, err := New(cfg.Root)
	if err != nil {
		return nil, err
	}
	if cfg.UID != nil {
		v.UID = *cfg.UID
	}
	if cfg.GID != nil {
		v.GID = *cfg.GID
	}
	auth, err := NewAuth(cfg.User, cfg.Hash, cfg.Secret, time.Duration(cfg.TTLHours)*time.Hour)
	if err != nil {
		return nil, err
	}
	if cfg.Title == "" {
		cfg.Title = "vault"
	}
	cfg.Base = normalizeBase(cfg.Base)
	auth.Guest = cfg.Guest
	if cfg.EditorUser != "" && cfg.EditorHash != "" {
		if err := bcryptValidate(cfg.EditorHash); err != nil {
			return nil, fmt.Errorf("editor_hash: %w", err)
		}
		auth.EditorUser = cfg.EditorUser
		auth.EditorHash = cfg.EditorHash
	}
	themes, err := loadThemes(cfg.ThemeFile)
	if err != nil {
		logf("темы: файл %s не прочитан: %v (будет создан заново)", cfg.ThemeFile, err)
	}
	s := &Server{
		cfg:      cfg,
		v:        v,
		renderer: NewRenderer(v, cfg.Base),
		auth:     auth,
		themes:   themes,
		version:  version,
		logf:     logf,
	}
	s.tpl = template.Must(template.New("vault").Funcs(template.FuncMap{
		"ago":  agoRU,
		"size": sizeRU,
	}).Parse(vaultTemplates))
	if cfg.DAV != nil && cfg.DAV.Enabled {
		if cfg.DAV.Listen == "" {
			cfg.DAV.Listen = "127.0.0.1:8091"
		}
		if err := checkDAVListen(cfg.DAV.Listen); err != nil {
			return nil, err
		}
		davAuth := auth
		if strings.TrimSpace(cfg.DAV.Hash) != "" {
			davUser := cfg.DAV.User
			if davUser == "" {
				davUser = cfg.User
			}
			davAuth, err = NewAuth(davUser, cfg.DAV.Hash, cfg.Secret, time.Duration(cfg.TTLHours)*time.Hour)
			if err != nil {
				return nil, fmt.Errorf("dav: %w", err)
			}
		}
		s.dav = newDAVHandler(v, davAuth, cfg.ReadOnly, logf)
	}
	s.mux = s.routes()
	return s, nil
}

// Handler отдаёт маршрутизатор с разбором префикса.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, detected := splitBase(r.URL.Path, s.cfg.Base)
		if detected != "" {
			r.URL.Path = p
			// RawPath должен остаться согласованным с Path: при срезании
			// префикса он устаревает, и EscapedPath() (а по нему ServeMux
			// разбирает {path...}) начал бы считать заново — с «/vault» в
			// начале. Пустое значение заставляет Go экранировать Path.
			r.URL.RawPath = ""
		}
		// Префикс для ссылок берётся из конфига, если он задан: Funnel срезает
		// /vault, и по одному запросу отличить «снаружи» от «в LAN» нельзя.
		base := s.cfg.Base
		if base == "" {
			base = detected
		}
		r = r.WithContext(context.WithValue(r.Context(), baseKey{}, base))
		// nonce нужен и заголовку CSP, и шаблону: генерируем до обоих.
		nonce := newNonce()
		r = r.WithContext(context.WithValue(r.Context(), nonceKey{}, nonce))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		// CSP: инлайновые <script> в шаблонах разрешаем по nonce, стили —
		// 'unsafe-inline' (vaultCSS вставляется в <style>). img-src https:
		// нужен, пока в заметках бывают внешние картинки.
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; "+
				"script-src 'self' 'nonce-"+nonce+"'; "+
				"style-src 'self' 'unsafe-inline'; "+
				"img-src 'self' data: blob: https:; "+
				"font-src 'self' data:; "+
				"connect-src 'self'; "+
				"frame-src 'self'; "+
				"object-src 'none'; base-uri 'none'; "+
				"form-action 'self'; frame-ancestors 'none'")
		if isSecureRequest(r) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		s.mux.ServeHTTP(noSendfile{w}, r)
	})
}

// normalizeBase приводит префикс к виду "" или "/vault".
func normalizeBase(b string) string {
	b = strings.TrimSpace(b)
	b = strings.TrimSuffix(b, "/")
	if b == "" || b == "/" {
		return ""
	}
	if !strings.HasPrefix(b, "/") {
		b = "/" + b
	}
	return b
}

// splitBase отделяет известный префикс. Кроме явного Base поддерживается
// /vault: так vault открывается и в LAN по «длинному» адресу.
func splitBase(p, cfgBase string) (string, string) {
	var prefixes []string
	if b := strings.TrimSuffix(cfgBase, "/"); b != "" && b != "/" {
		prefixes = append(prefixes, b)
	}
	prefixes = append(prefixes, "/vault")
	for _, pre := range prefixes {
		if p == pre {
			return "/", pre
		}
		if strings.HasPrefix(p, pre+"/") {
			return p[len(pre):], pre
		}
	}
	if p == "" {
		p = "/"
	}
	return p, ""
}

func (s *Server) base(r *http.Request) string {
	if b, ok := r.Context().Value(baseKey{}).(string); ok {
		return b
	}
	return ""
}

// noSendfile прячет у ответа io.ReaderFrom. Нужно для iOS: sendfile(2) там
// запрещён песочницей (SIGSYS), а net/http и webdav используют его
// автоматически, отдавая файл с диска, — демон падал прямо во время ответа.
// Без ReaderFrom копирование идёт обычным буфером.
type noSendfile struct{ http.ResponseWriter }

// NoSendfile оборачивает обработчик так, чтобы файлы уходили без sendfile.
// Применяется к обоим слушателям: UI и WebDAV.
func NoSendfile(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(noSendfile{w}, r)
	})
}

func (s *Server) routes() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", s.handleIndex)
	m.HandleFunc("GET /login", s.handleLoginPage)
	m.HandleFunc("POST /login", s.handleLogin)
	m.HandleFunc("POST /guest", s.handleGuest)
	m.HandleFunc("GET /guest", methodNotAllowed)
	m.HandleFunc("POST /logout", s.handleLogout)
	m.HandleFunc("GET /logout", methodNotAllowed)
	m.HandleFunc("POST /theme", s.handleTheme)
	m.HandleFunc("GET /theme", methodNotAllowed)
	m.HandleFunc("GET /n/{path...}", s.handleNote)
	m.HandleFunc("GET /e/{path...}", s.handleEdit)
	m.HandleFunc("POST /save", s.handleSave)
	m.HandleFunc("GET /new", s.handleNewPage)
	m.HandleFunc("POST /new", s.handleNew)
	m.HandleFunc("GET /search", s.handleSearch)
	m.HandleFunc("GET /files/{path...}", s.handleFile)
	m.HandleFunc("GET /static/{path...}", s.handleStatic)
	m.HandleFunc("POST /api/preview", s.handlePreview)
	m.HandleFunc("POST /api/task", s.handleTask)
	m.HandleFunc("POST /api/move", s.handleAPIMove)
	m.HandleFunc("GET /api/tree", s.handleAPITree)
	m.HandleFunc("GET /api/note", s.handleAPINote)
	m.HandleFunc("POST /api/save", s.handleAPISave)
	m.HandleFunc("POST /api/new", s.handleAPINew)
	m.HandleFunc("POST /api/rename", s.handleAPIRename)
	m.HandleFunc("POST /api/duplicate", s.handleAPIDuplicate)
	m.HandleFunc("POST /api/delete", s.handleAPIDelete)
	m.HandleFunc("POST /api/blocklink", s.handleAPIBlockLink)
	m.HandleFunc("POST /api/upload", s.handleAPIUpload)
	m.HandleFunc("GET /api/session", s.handleAPISession)
	m.HandleFunc("GET /api/quick", s.handleAPIQuick)
	m.HandleFunc("GET /api/search", s.handleAPISearch)
	m.HandleFunc("POST /delete", s.handleDelete)
	m.HandleFunc("GET /trash", s.handleTrash)
	m.HandleFunc("POST /restore", s.handleRestore)
	m.HandleFunc("POST /purge", s.handlePurge)
	m.HandleFunc("POST /trash/empty", s.handleEmptyTrash)
	m.HandleFunc("GET /healthz", s.handleHealth)
	return m
}

// ---------- данные для шаблонов ----------

type group struct {
	Dir   string
	Notes []noteLink
}

type noteLink struct {
	Title string
	Path  string
	URL   string
	Dir   string
	Mod   time.Time
	Size  int64
}

type noteView struct {
	Title     string
	Path      string
	URL       string
	EditURL   string
	HTML      template.HTML
	Raw       string
	Mod       int64
	Empty     bool
	Backlinks []noteLink
	Outgoing  []OutLink
}

type hitView struct {
	Title string
	URL   string
	Line  int
	Text  string
	File  bool
}

// trashView — строка на странице корзины.
type trashView struct {
	Path string
	URL  string
	Size int64
	Mod  time.Time
}

type pageData struct {
	Title  string
	Base   string
	Logged bool
	// Guest — вошедший только читает: кнопки правки и создания скрыты, а
	// сервер всё равно откажет на /e, /save, /new и /api/task.
	Guest bool
	// GuestAllowed — в конфиге включён гостевой вход (показывать кнопку).
	GuestAllowed bool
	ReadOnly     bool
	CanWrite     bool
	Caps         Capabilities
	Version      string
	Notice       string
	Err          string
	VaultTitle   string
	Groups       []group
	Count        int
	Note         *noteView
	Raw          string
	Query        string
	Hits         []hitView
	User         string
	Locked       bool
	// Next — куда вернуть после входа (безопасный относительный путь).
	Next string
	// Nonce — для CSP: инлайновые <script> в шаблонах разрешены только с ним.
	Nonce string

	// Сайдбар: дерево папок и подсветка открытой заметки. Собирается в
	// render(), потому что нужно всем страницам кроме входа.
	Tree   []*treeNode
	Active string
	// Recent — свежие заметки для главной.
	Recent []noteLink
	// Trash — содержимое корзины (страница /trash).
	Trash []trashView
	// AssetVer — хэш vault.js для cache-busting (?v=...).
	AssetVer string
	// Theme — тема оформления текущего аккаунта, ThemeColor — значение
	// <meta name="theme-color"> для неё, Themes — список для меню (themeDefs).
	Theme      string
	ThemeColor string
	Themes     []themeDef
}

// ---------- вспомогательное ----------

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name string, data pageData) {
	data.Base = s.baseURL(r)
	if n, ok := r.Context().Value(nonceKey{}).(string); ok {
		data.Nonce = n
	}
	data.Version = s.version
	data.VaultTitle = s.cfg.Title
	data.AssetVer = assetVersion("vault.js")
	data.ReadOnly = s.cfg.ReadOnly
	role := s.role(r)
	data.Logged = role != RoleNone
	data.Guest = role == RoleGuest
	data.Caps = capsOf(role, s.cfg.ReadOnly)
	data.CanWrite = data.Caps.Write
	data.GuestAllowed = s.cfg.Guest
	// Тема — из хранилища аккаунта; рендерится в <html data-theme>, поэтому
	// страница приходит уже в нужной теме, без перекраски скриптом.
	data.Theme = s.themeFor(r, role)
	data.ThemeColor = themeColor(data.Theme)
	data.Themes = themeDefs
	// Дерево нужно всем страницам, кроме формы входа: там сайдбару не место.
	if data.Logged {
		if tree, err := buildTree(s.v.Root, data.Base, data.Active); err == nil {
			data.Tree = tree
			markTree(tree, data.Active)
		} else {
			s.logf("дерево каталогов: %v", err)
		}
	}
	var buf bytes.Buffer
	if err := s.tpl.ExecuteTemplate(&buf, name, data); err != nil {
		s.logf("шаблон %s: %v", name, err)
		http.Error(w, "внутренняя ошибка шаблона", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// role сообщает, кто пришёл по cookie: владелец, гость или никто.
func (s *Server) role(r *http.Request) Role {
	c, err := r.Cookie(authCookieName)
	if err != nil {
		return RoleNone
	}
	role, ok := s.auth.Valid(c.Value, time.Now())
	if !ok {
		return RoleNone
	}
	return role
}

func (s *Server) loggedIn(r *http.Request) bool { return s.role(r) != RoleNone }

// caps — права по роли и режиму «только чтение».
func (s *Server) caps(r *http.Request) Capabilities {
	return capsOf(s.role(r), s.cfg.ReadOnly)
}

// canWrite — правка и файловые операции (владелец и ограниченный редактор).
func (s *Server) canWrite(r *http.Request) bool {
	return s.caps(r).Write
}

// canTrash — удаление в корзину. Отдельно от canWrite: редактор умеет
// удалять, но очищать корзину (canPurge) — нет.
func (s *Server) canTrash(r *http.Request) bool { return s.caps(r).Trash }

// canPurge — безвозвратная очистка корзины (только владелец).
func (s *Server) canPurge(r *http.Request) bool { return s.caps(r).Purge }

// canRestore — восстановление из корзины (владелец и редактор).
func (s *Server) canRestore(r *http.Request) bool { return s.caps(r).Restore }

// gate пускает дальше или показывает форму входа. Для GET — страница (200),
// для остального — 401: молча редиректить POST нельзя, форма потеряется.
func (s *Server) gate(w http.ResponseWriter, r *http.Request) bool {
	if s.loggedIn(r) {
		return true
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"нужен вход"}`)
		return false
	}
	// Запоминаем адрес, на который пришёл неавторизованный запрос: после
	// входа вернём человека туда же (в том числе на #заголовок или #^block).
	s.render(w, r, http.StatusOK, "login", pageData{
		Title: s.cfg.Title, Base: s.base(r), Next: nextURL(s.base(r), r),
	})
	return false
}

// nextURL — безопасный адрес возврата после входа: относительный путь с
// префиксом сервиса. Служебные адреса (вход, выход, гость, healthz, поиск без
// запроса) не запоминаем: после входа человеку там делать нечего.
func nextURL(base string, r *http.Request) string {
	if r.Method != http.MethodGet {
		return ""
	}
	p := r.URL.EscapedPath()
	if p == "" || p == "/" || p == base || p == base+"/" || strings.HasSuffix(p, "/login") {
		return ""
	}
	switch {
	case strings.HasSuffix(p, "/logout"), strings.HasSuffix(p, "/guest"), strings.HasSuffix(p, "/healthz"):
		return ""
	case strings.HasSuffix(p, "/search") && r.URL.RawQuery == "":
		return ""
	}
	u := base + p
	if q := r.URL.RawQuery; q != "" {
		u += "?" + q
	}
	return u
}

func (s *Server) fail(w http.ResponseWriter, status int, msg string) {
	s.logf("http %d: %s", status, msg)
	http.Error(w, msg, status)
}

// failPath — единый ответ на ошибки путей: «плохой путь» и «нет файла» — это
// 4xx, а не 500. Текст ошибки может содержать путь файловой системы, поэтому
// в ответ он не попадает — только в лог.
func (s *Server) failPath(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		s.fail(w, http.StatusNotFound, "не найдено")
	case errors.Is(err, ErrBadPath):
		s.fail(w, http.StatusBadRequest, "плохой путь")
	default:
		s.logf("путь: %v", err)
		http.Error(w, "ошибка хранилища", http.StatusInternalServerError)
	}
}

// baseURL — префикс для ссылок в текущем запросе.
func (s *Server) baseURL(r *http.Request) string { return s.base(r) }

func (s *Server) noteURL(base, rel string) string { return base + "/n/" + escapePath(rel) }

func (s *Server) editURL(base, rel string) string { return base + "/e/" + escapePath(rel) }

// ---------- обработчики ----------

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	notes, err := s.v.List()
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "не читается папка заметок: "+err.Error())
		return
	}
	base := s.baseURL(r)
	// Главная — не список всего: дерево уже в сайдбаре. Здесь свежие заметки,
	// как «Recent» в Obsidian.
	limit := 8
	recent := make([]noteLink, 0, limit)
	for i, n := range notes {
		if i >= limit {
			break
		}
		recent = append(recent, noteLink{
			Title: n.Title, Path: n.Path, URL: s.noteURL(base, n.Path),
			Dir: n.Dir, Mod: n.Mod, Size: n.Size,
		})
	}
	s.render(w, r, http.StatusOK, "index", pageData{
		Title: s.cfg.Title, Base: base, Count: len(notes), Recent: recent,
	})
}

func (s *Server) handleNote(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	rel := r.PathValue("path")
	clean, err := s.v.Clean(rel)
	if err != nil {
		s.failPath(w, err)
		return
	}
	src, err := s.v.Read(clean)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			s.render(w, r, http.StatusNotFound, "note", pageData{
				Title: "нет заметки", Note: nil,
				Err: "Заметка «" + clean + "» не найдена.",
			})
			return
		}
		s.failPath(w, err)
		return
	}
	base := s.baseURL(r)
	rr := *s.renderer
	rr.Base = base
	html, err := rr.MarkdownAnnotated(src, clean)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "рендер: "+err.Error())
		return
	}
	title := strings.TrimSuffix(path.Base(clean), path.Ext(clean))
	back, _ := s.v.Backlinks(clean)
	out, _ := s.v.Outgoing(clean)
	for i := range out {
		if out[i].Path != "" {
			out[i].URL = s.noteURL(base, out[i].Path)
		}
	}
	view := &noteView{
		Title: title, Path: clean,
		URL: s.noteURL(base, clean), EditURL: s.editURL(base, clean),
		HTML: template.HTML(html), Raw: src, Empty: strings.TrimSpace(src) == "",
		Outgoing: out,
	}
	for _, n := range back {
		view.Backlinks = append(view.Backlinks, noteLink{
			Title: n.Title, Path: n.Path, URL: s.noteURL(base, n.Path), Dir: n.Dir, Mod: n.Mod,
		})
	}
	if st, err := mustMod(s.v, clean); err == nil {
		view.Mod = st
	}
	s.render(w, r, http.StatusOK, "note", pageData{
		Title: title + " · " + s.cfg.Title, Note: view, Base: base, Active: clean,
		CanWrite: s.canWrite(r),
	})
}

// mustMod — mtime в наносекундах: редактор присылает его назад при сохранении,
// и по расхождению сервер понимает, что файл изменили снаружи.
func mustMod(v *Vault, rel string) (int64, error) {
	st, err := v.Stat(rel)
	if err != nil {
		return 0, err
	}
	return st.ModTime().UnixNano(), nil
}

func (s *Server) handleEdit(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	if !s.canWrite(r) {
		s.fail(w, http.StatusForbidden, "только чтение")
		return
	}
	rel := r.PathValue("path")
	clean, err := s.v.Clean(rel)
	if err != nil {
		s.fail(w, http.StatusBadRequest, "плохой путь: "+err.Error())
		return
	}
	base := s.baseURL(r)
	title := strings.TrimSuffix(path.Base(clean), path.Ext(clean))
	src, err := s.v.Read(clean)
	notice := ""
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			src = "# " + title + "\n\n"
			notice = "Заметки ещё нет: сохранение создаст её."
		} else {
			s.fail(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	s.render(w, r, http.StatusOK, "edit", pageData{
		Title: "правка · " + title, Base: base, Raw: src, Notice: notice, Active: clean,
		Note: &noteView{Title: title, Path: clean, URL: s.noteURL(base, clean), EditURL: s.editURL(base, clean)},
	})
}

func (s *Server) handleSave(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	if !s.canWrite(r) {
		s.fail(w, http.StatusForbidden, "только чтение")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	if err := r.ParseForm(); err != nil {
		s.fail(w, http.StatusBadRequest, "не разобрать форму: "+err.Error())
		return
	}
	clean, err := s.v.Clean(r.FormValue("path"))
	if err != nil {
		s.fail(w, http.StatusBadRequest, "плохой путь: "+err.Error())
		return
	}
	if err := s.v.Write(clean, r.FormValue("content")); err != nil {
		base := s.baseURL(r)
		title := strings.TrimSuffix(path.Base(clean), path.Ext(clean))
		s.render(w, r, http.StatusBadRequest, "edit", pageData{
			Title: "правка · " + title, Base: base, Raw: r.FormValue("content"), Active: clean,
			Err:  "Не сохранилось: " + err.Error(),
			Note: &noteView{Title: title, Path: clean, URL: s.noteURL(base, clean), EditURL: s.editURL(base, clean)},
		})
		return
	}
	s.logf("сохранено %s (%d байт)", clean, len(r.FormValue("content")))
	s.touchTrigger()
	http.Redirect(w, r, s.noteURL(s.baseURL(r), clean), http.StatusSeeOther)
}

func (s *Server) handleNewPage(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	if !s.canWrite(r) {
		s.fail(w, http.StatusForbidden, "только чтение")
		return
	}
	s.render(w, r, http.StatusOK, "new", pageData{Title: "новая заметка", Base: s.baseURL(r)})
}

func (s *Server) handleNew(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	if !s.canWrite(r) {
		s.fail(w, http.StatusForbidden, "только чтение")
		return
	}
	rel := r.FormValue("path")
	clean, err := s.v.Create(rel)
	if err != nil {
		s.render(w, r, http.StatusBadRequest, "new", pageData{
			Title: "новая заметка", Base: s.baseURL(r), Err: "Не создалось: " + err.Error(),
		})
		return
	}
	s.touchTrigger()
	http.Redirect(w, r, s.editURL(s.baseURL(r), clean), http.StatusSeeOther)
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	base := s.baseURL(r)
	hits, err := s.v.Search(q, 100)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]hitView, 0, len(hits))
	for _, h := range hits {
		v := hitView{Title: h.Title, Line: h.Line, Text: h.Text, File: h.File}
		if h.File {
			v.URL = base + "/files/" + escapePath(h.Path)
		} else {
			v.URL = s.noteURL(base, h.Path)
		}
		out = append(out, v)
	}
	s.render(w, r, http.StatusOK, "search", pageData{
		Title: "поиск · " + s.cfg.Title, Base: base, Query: q, Hits: out,
	})
}

func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	full, err := s.v.Abs(r.PathValue("path"))
	if err != nil {
		s.fail(w, http.StatusBadRequest, "плохой путь: "+err.Error())
		return
	}
	f, err := os.Open(full)
	if err != nil {
		s.fail(w, http.StatusNotFound, "нет файла")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		s.fail(w, http.StatusNotFound, "нет файла")
		return
	}
	ct, inline := contentTypeFor(full)
	w.Header().Set("Content-Type", ct)
	if r.URL.Query().Get("download") != "" {
		// ?download=1 — принудительное скачивание для заметок и вложений.
		// filename* с UTF-8: русские имена в заголовке иначе ломаются.
		// filepath.Base, а не path.Base: на Windows путь приходит с «\».
		w.Header().Set("Content-Disposition", `attachment; filename="download`+path.Ext(full)+`"; filename*=UTF-8''`+url.PathEscape(filepath.Base(full)))
	} else if !inline {
		w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(full)+`"`)
	}
	// Файлы показываются в модалке через iframe с этого же origin. Общий
	// middleware ставит X-Frame-Options: DENY, и браузер вместо pdf рисовал
	// пустую рамку — файл вроде бы «не отдаётся», хотя отвечал 200. Встраивать
	// разрешаем только своим страницам.
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	if strings.HasSuffix(strings.ToLower(full), ".svg") {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox; frame-ancestors 'self'")
	} else if strings.HasSuffix(strings.ToLower(full), ".pdf") {
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	}
	w.Header().Set("Cache-Control", "private, max-age=300")
	http.ServeContent(w, r, filepath.Base(full), st.ModTime(), f)
}

// contentTypeFor отдаёт тип и «можно ли показывать в браузере». Всё, что может
// исполниться на нашем origin (html, js, svg-со-скриптом), либо не отдаётся
// inline, либо получает sandbox-CSP.
func contentTypeFor(name string) (string, bool) {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".bmp":
		return mime.TypeByExtension(ext), true
	case ".svg":
		return "image/svg+xml", true
	case ".pdf":
		return "application/pdf", true
	case ".mp3", ".m4a", ".aac", ".ogg", ".opus", ".wav", ".flac":
		return mime.TypeByExtension(ext), true
	case ".mp4", ".webm", ".mov", ".m4v":
		return mime.TypeByExtension(ext), true
	case ".txt", ".log", ".csv", ".md", ".json", ".yaml", ".yml":
		return "text/plain; charset=utf-8", true
	}
	if ct := mime.TypeByExtension(ext); strings.HasPrefix(ct, "image/") || strings.HasPrefix(ct, "audio/") || strings.HasPrefix(ct, "video/") {
		return ct, true
	}
	return "application/octet-stream", false
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	if err := r.ParseForm(); err != nil {
		s.fail(w, http.StatusBadRequest, err.Error())
		return
	}
	from := r.FormValue("path")
	if clean, err := s.v.Clean(from); err == nil {
		from = clean
	}
	rr := *s.renderer
	rr.Base = s.baseURL(r)
	html, err := rr.MarkdownAnnotated(r.FormValue("content"), from)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"html": html})
}

// handleHealth не требует входа: по нему проверяют живость демона (деплой,
// панель). Никаких имён файлов он не отдаёт.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// Детали (адрес хранилища, число заметок, состав аккаунтов) — только
	// владельцу: адрес публикуется через Funnel, а редактору и гостю эти
	// данные не нужны. Анонимно и для них — просто «жив», без обхода дерева.
	if s.role(r) != RoleOwner {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		return
	}
	notes, err := s.v.List()
	if err != nil {
		// Текст ошибки содержит путь ФС — только в лог.
		s.logf("healthz: %v", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok": true, "notes": len(notes), "version": s.version,
		"root": s.cfg.Root, "read_only": s.cfg.ReadOnly,
		"editor": s.cfg.EditorUser != "", "guest": s.cfg.Guest,
	})
}

// methodNotAllowed — для действий, которые чужой сайт не должен уметь
// дёрнуть картинкой или редиректом (разлогин, гостевой вход). Разлогин
// чужой страницей — это DoS сессии, пусть будет только POST.
func methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "POST")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusMethodNotAllowed)
	_, _ = io.WriteString(w, "только POST")
}

// ---------- вход ----------

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	base := s.baseURL(r)
	next := safeNext(r.URL.Query().Get("next"), base)
	if s.loggedIn(r) {
		http.Redirect(w, r, firstNonEmpty(next, base+"/"), http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, "login", pageData{Title: s.cfg.Title, Base: base, Next: next})
}

// safeNext проверяет адрес возврата: разрешён только относительный путь
// внутри сервиса. «//host», «http://…», «javascript:» отбрасываются —
// иначе это открытая переадресация.
func safeNext(raw, base string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "/") {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		return ""
	}
	// Обратный слэш браузеры трактуют как «/» в special-схемах: «/\evil.com»
	// увёл бы на чужой хост, хотя начинается с одного слэша.
	if strings.ContainsRune(raw, '\\') {
		return ""
	}
	if strings.Contains(raw, "://") || strings.ContainsAny(raw, "\r\n\t") {
		return ""
	}
	if base != "" && raw != base && !strings.HasPrefix(raw, base+"/") {
		// Путь без префикса отдаёт тот же контент (Funnel срезает base) —
		// добавляем префикс, чтобы после входа адрес был согласован.
		raw = base + raw
	}
	return raw
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	base := s.baseURL(r)
	if s.auth.Locked(ip) {
		s.render(w, r, http.StatusTooManyRequests, "login", pageData{
			Title: s.cfg.Title, Base: base, Locked: true,
			Err: "Слишком много неудачных попыток. Подождите 5 минут.",
		})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		s.fail(w, http.StatusBadRequest, err.Error())
		return
	}
	user := r.FormValue("user")
	pass := r.FormValue("password")
	editor := false
	ok := s.auth.Check(user, pass)
	if !ok && s.auth.CheckEditor(user, pass) {
		ok = true
		editor = true
	}
	if !ok {
		s.auth.Fail(ip)
		s.logf("вход: отказ для %q с %s", user, ip)
		s.render(w, r, http.StatusUnauthorized, "login", pageData{
			Title: s.cfg.Title, Base: base, User: user, Err: "Неверный логин или пароль.",
		})
		return
	}
	s.auth.Reset(ip)
	tok := s.auth.Token(time.Now())
	ttl := s.auth.ttl
	if editor {
		tok = s.auth.EditorToken(time.Now())
		if s.cfg.EditorTTLHours > 0 {
			ttl = time.Duration(s.cfg.EditorTTLHours) * time.Hour
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
		MaxAge:   int(ttl / time.Second),
	})
	if editor {
		s.logf("вход: редактор %q с %s", user, ip)
	} else {
		s.logf("вход: %q с %s", user, ip)
	}
	http.Redirect(w, r, firstNonEmpty(safeNext(r.FormValue("next"), s.baseURL(r)), s.baseURL(r)+"/"), http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	// Отзываем nonce, а не только стираем cookie в браузере: старая cookie,
	// скопированная до выхода, больше не пройдёт.
	if c, err := r.Cookie(authCookieName); err == nil && c.Value != "" {
		s.auth.Revoke(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name: authCookieName, Value: "", Path: "/", HttpOnly: true, MaxAge: -1,
	})
	http.Redirect(w, r, s.baseURL(r)+"/", http.StatusSeeOther)
}

// handleTheme запоминает тему за текущим аккаунтом. Это не секрет и не
// право, но вход обязателен: иначе любой прохожий писал бы в файл состояний.
// Без JS форма отправляется обычным POST и возвращает на ту же страницу;
// с JS клиент шлёт fetch с X-Pixie-Async и получает 204.
func (s *Server) handleTheme(w http.ResponseWriter, r *http.Request) {
	role := s.role(r)
	if role == RoleNone {
		http.Error(w, "нужен вход", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, http.StatusBadRequest, "не разобрать форму")
		return
	}
	theme := strings.TrimSpace(r.FormValue("theme"))
	if !validTheme(theme) {
		s.fail(w, http.StatusBadRequest, "неизвестная тема")
		return
	}
	if role == RoleGuest {
		// Гость — cookie, а не файл состояния: гостей может быть сколько
		// угодно, и сервер не должен копить их темы. У каждого браузера своя.
		http.SetCookie(w, &http.Cookie{
			Name: themeCookieName, Value: theme, Path: "/", MaxAge: themeCookieAge,
			HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isSecureRequest(r),
		})
	} else if err := s.themes.set(s.themeKey(role), theme); err != nil {
		s.logf("тема: %v", err)
		s.fail(w, http.StatusInternalServerError, "не сохранить тему")
		return
	}
	if r.Header.Get("X-Pixie-Async") == "1" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	next := safeNext(r.FormValue("next"), s.baseURL(r))
	if next == "" {
		next = s.baseURL(r) + "/"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// handleGuest пускает без пароля, но только читать. Cookie подписана тем же
// ключом, что и у владельца, но с именем guest: роль проверяется на сервере,
// поэтому подделанная кнопка «править» в браузере ничего не даст.
func (s *Server) handleGuest(w http.ResponseWriter, r *http.Request) {
	// Кнопка на странице входа — GET-форма со скрытым next; параметр в адресе
	// тоже принимаем (старые ссылки, прямые запросы). Разбор формы нужен до
	// редиректа: r.FormValue ниже читает его только для POST.
	_ = r.ParseForm()
	tok := s.auth.GuestToken(time.Now())
	if tok == "" {
		s.fail(w, http.StatusForbidden, "гостевой вход выключен")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
		MaxAge:   int(s.auth.ttl / time.Second),
	})
	s.logf("вход: гость с %s", clientIP(r))
	http.Redirect(w, r, firstNonEmpty(safeNext(r.FormValue("next"), s.baseURL(r)), s.baseURL(r)+"/"), http.StatusSeeOther)
}

// handleTask ставит или снимает галочку у задачи в заметке. Пишется только
// один символ в файле, поэтому синхронизация не считает заметку изменённой
// целиком.
func (s *Server) handleTask(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	if !s.canWrite(r) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"только чтение"}`)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		s.fail(w, http.StatusBadRequest, "не разобрать форму: "+err.Error())
		return
	}
	clean, err := s.v.Clean(r.FormValue("path"))
	if err != nil {
		s.fail(w, http.StatusBadRequest, "плохой путь: "+err.Error())
		return
	}
	n, err := strconv.Atoi(r.FormValue("n"))
	if err != nil || n < 0 {
		s.fail(w, http.StatusBadRequest, "плохой номер задачи")
		return
	}
	checked := r.FormValue("checked") == "1"
	if err := s.v.SetTask(clean, n, checked); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrNoTask) || errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		s.fail(w, status, "задача: "+err.Error())
		return
	}
	s.touchTrigger()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	var mod int64
	if m, e := mustMod(s.v, clean); e == nil {
		mod = m
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "checked": checked, "mod": mod})
}

// respondJSON отдаёт JSON с запретом кеширования.
func respondJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// handleDelete убирает заметку в корзину (не безвозвратно).
func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	if !s.gate(w, r) {
		return
	}
	if !s.canWrite(r) {
		s.fail(w, http.StatusForbidden, "только чтение")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		s.fail(w, http.StatusBadRequest, "не разобрать форму: "+err.Error())
		return
	}
	clean, err := s.v.Clean(r.FormValue("path"))
	if err != nil {
		s.fail(w, http.StatusBadRequest, "плохой путь: "+err.Error())
		return
	}
	if err := s.v.Delete(clean); err != nil {
		s.fail(w, http.StatusInternalServerError, "удаление: "+err.Error())
		return
	}
	s.logf("в корзину: %s", clean)
	s.touchTrigger()
	http.Redirect(w, r, s.baseURL(r)+"/", http.StatusSeeOther)
}

// handleTrash — страница корзины: что удалено и когда, с кнопками
// «восстановить» и «удалить навсегда». Только владелец: гость и read-only
// получают 403.
func (s *Server) handleTrash(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	if !s.caps(r).ReadTrash && !s.caps(r).Trash {
		s.fail(w, http.StatusForbidden, "только чтение")
		return
	}
	items, err := s.v.Trash()
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "корзина: "+err.Error())
		return
	}
	base := s.baseURL(r)
	out := make([]trashView, 0, len(items))
	for _, it := range items {
		out = append(out, trashView{
			Path: it.Path,
			URL:  base + "/files/" + escapePath(it.Path),
			Size: it.Size,
			Mod:  it.Mod,
		})
	}
	s.render(w, r, http.StatusOK, "trash", pageData{Title: "корзина · " + s.cfg.Title, Base: base, Trash: out})
}

// handleRestore возвращает файл из корзины на исходное место.
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	if !s.canRestore(r) {
		s.fail(w, http.StatusForbidden, "восстанавливать нельзя")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		s.fail(w, http.StatusBadRequest, "не разобрать форму: "+err.Error())
		return
	}
	dst, err := s.v.Restore(r.FormValue("path"))
	if err != nil {
		s.failPath(w, err)
		return
	}
	s.logf("восстановлено: %s", dst)
	s.touchTrigger()
	http.Redirect(w, r, s.noteURL(s.baseURL(r), dst), http.StatusSeeOther)
}

// handlePurge удаляет файл из корзины навсегда.
func (s *Server) handlePurge(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	if !s.canPurge(r) {
		s.fail(w, http.StatusForbidden, "очищать корзину нельзя")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		s.fail(w, http.StatusBadRequest, "не разобрать форму: "+err.Error())
		return
	}
	if err := s.v.Purge(r.FormValue("path")); err != nil {
		s.failPath(w, err)
		return
	}
	s.logf("удалено навсегда: %s", r.FormValue("path"))
	s.touchTrigger()
	http.Redirect(w, r, s.baseURL(r)+"/trash", http.StatusSeeOther)
}

// handleEmptyTrash очищает корзину целиком. Как и точечный Purge — только
// владелец: редактору доступно удаление в корзину и восстановление, но не
// безвозвратная зачистка.
func (s *Server) handleEmptyTrash(w http.ResponseWriter, r *http.Request) {
	if !s.gate(w, r) {
		return
	}
	if !s.canPurge(r) {
		s.fail(w, http.StatusForbidden, "очищать корзину нельзя")
		return
	}
	n, err := s.v.EmptyTrash()
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "очистка корзины: "+err.Error())
		return
	}
	if n > 0 {
		s.logf("корзина очищена: файлов %d", n)
		s.touchTrigger()
	}
	http.Redirect(w, r, s.baseURL(r)+"/trash", http.StatusSeeOther)
}

// clientIP — адрес клиента для лимита входов. X-Forwarded-For учитываем
// только если соединение пришло с петли: за Funnel/tailscale там и правда
// 127.0.0.1, а в LAN такой пир — настоящий клиент, и заголовок он подделывает.
func clientIP(r *http.Request) string {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if net.ParseIP(first) != nil {
				return first
			}
		}
	}
	return host
}

// isSecureRequest — был ли запрос по TLS. X-Forwarded-Proto принимаем по тому
// же правилу, что и XFF: только от петли, иначе любой в LAN «включил» бы
// Secure у cookie и сломал себе вход.
func isSecureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// ---------- мелочи для шаблонов ----------

func agoRU(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "только что"
	case d < time.Hour:
		return fmt.Sprintf("%d мин назад", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d ч назад", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d дн назад", int(d.Hours()/24))
	}
	return t.Format("02.01.2006")
}

func sizeRU(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d Б", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f КБ", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f МБ", float64(n)/(1024*1024))
}

func mustAbs(v *Vault, rel string) string {
	full, err := v.Abs(rel)
	if err != nil {
		return ""
	}
	return full
}

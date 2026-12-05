package panel

// panelauth.go — пароль на /panel.
//
// Панель умеет перезапускать юниты, читать логи и править конфиг туннелей,
// поэтому наружу (Tailscale Funnel и любая другая публикация) её нельзя
// отдавать без пароля: сейчас единственная защита — необязательный
// `-panel-token`, а без него порт 80 открыт всей локалке.
//
// Схема без внешних зависимостей, кроме bcrypt:
//
//	/var/mobile/pixie/etc/panel-auth.json
//	  {"enabled":true,"user":"admin","hash":"$2a$12$…","secret":"…","ttl_hours":12}
//
//	cookie pixie_panel = base64url(payload) "." base64url(HMAC-SHA256(secret, payload))
//	payload            = user "|" exp "|" nonce
//
// Файл перечитывается по mtime: правки с телефона подхватываются без
// перезапуска pixie. Битый файл — fail closed: панель закрывается совсем,
// разлочить можно только `-panel-auth-setup`. Файла нет — тоже fail closed:
// «не настроено» не значит «открыто всем», иначе достаточно удалить/потерять
// panel-auth.json, чтобы панель под root отдалась любому, кто видит порт.
//
// Пароль ставится из панели («Безопасность») или офлайн-командой
// `pixie -panel-auth-setup` (читает user:password из stdin) — это же и способ
// восстановления, если пароль забыт или файл потерян.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	panelCookieName = "pixie_panel"
	panelBcryptCost = 12
	panelSessionTTL = 12 * time.Hour

	// После panelMaxFails неудач с одного адреса логин закрывается на
	// panelLockFor. Счётчик живёт panelFailMemory и сам себя чистит.
	panelMaxFails   = 8
	panelLockFor    = 5 * time.Minute
	panelFailMemory = 10 * time.Minute
)

//go:embed login.html
var loginPage []byte

type panelAuthConfig struct {
	Enabled  bool   `json:"enabled"`
	User     string `json:"user"`
	Hash     string `json:"hash"`
	Secret   string `json:"secret"`
	TTLHours int    `json:"ttl_hours,omitempty"`
}

type panelAuth struct {
	path string
	logf func(string, ...any)

	// cookiePath — Path атрибута cookie. Панель живёт по секретному адресу,
	// и cookie не должна уезжать на заглушку или чужие пути того же хоста.
	cookiePath string

	mu    sync.Mutex
	cfg   panelAuthConfig
	stamp time.Time
	size  int64

	badMu sync.Mutex
	bad   map[string]*panelFails
}

type panelFails struct {
	n     int
	until time.Time
	seen  time.Time
}

func newPanelAuth(path string, logf func(string, ...any)) *panelAuth {
	return &panelAuth{path: path, logf: logf, bad: map[string]*panelFails{}, cookiePath: "/panel"}
}

// setCookiePath задаёт Path для cookie панели. Пусто — /panel.
func (a *panelAuth) setCookiePath(p string) {
	p = strings.TrimSpace(p)
	if p == "" {
		p = "/panel"
	}
	a.cookiePath = p
}

// cookiePathOr — Path cookie с дефолтом, если поле не заполнено.
func (a *panelAuth) cookiePathOr() string {
	if a.cookiePath == "" {
		return "/panel"
	}
	return a.cookiePath
}

// closedAuthConfig — состояние «авторизация не настроена». Панель при нём
// закрыта: login.html показать можно, но ни пароль, ни cookie не пройдут,
// пока не выполнить `-panel-auth-setup`. Это же значение используется для
// битого файла.
func closedAuthConfig() panelAuthConfig {
	return panelAuthConfig{Enabled: true, User: "?", Hash: "!"}
}

// isClosedConfig — true, если текущее состояние это «закрыто из-за ошибки».
func (a *panelAuth) isClosedConfig() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.Enabled && a.cfg.Hash == "!"
}

// reload перечитывает файл, если он изменился. Вызывать без mu.
func (a *panelAuth) reload() {
	st, err := os.Stat(a.path)
	if err != nil {
		// Файла нет или он недоступен — fail closed, а не «авторизация
		// выключена». Иначе пропавший panel-auth.json открывает панель.
		wasClosed := a.isClosedConfig()
		a.mu.Lock()
		a.cfg, a.stamp, a.size = closedAuthConfig(), time.Time{}, 0
		a.mu.Unlock()
		if !wasClosed {
			if os.IsNotExist(err) {
				a.logf("panel-auth: %s нет — панель закрыта до -panel-auth-setup", a.path)
			} else {
				a.logf("panel-auth: %v — панель закрыта до -panel-auth-setup", err)
			}
		}
		return
	}
	a.mu.Lock()
	unchanged := !a.stamp.IsZero() && st.ModTime().Equal(a.stamp) && st.Size() == a.size
	a.mu.Unlock()
	if unchanged {
		return
	}

	raw, err := os.ReadFile(a.path)
	var cfg panelAuthConfig
	if err == nil {
		err = json.Unmarshal(raw, &cfg)
	}
	if err != nil {
		// fail closed: битый файл не должен открывать панель.
		a.mu.Lock()
		a.cfg = closedAuthConfig()
		a.stamp, a.size = st.ModTime(), st.Size()
		a.mu.Unlock()
		a.logf("panel-auth: %s битый (%v) — панель закрыта до -panel-auth-setup", a.path, err)
		return
	}
	if cfg.Enabled && cfg.User == "" {
		cfg.User = "admin"
	}
	if cfg.TTLHours <= 0 {
		cfg.TTLHours = int(panelSessionTTL / time.Hour)
	}
	if cfg.TTLHours > 720 {
		cfg.TTLHours = 720
	}

	a.mu.Lock()
	changed := a.cfg.Enabled != cfg.Enabled || a.cfg.User != cfg.User || a.cfg.Hash != cfg.Hash
	a.cfg, a.stamp, a.size = cfg, st.ModTime(), st.Size()
	a.mu.Unlock()

	if changed {
		if cfg.Enabled {
			a.logf("panel-auth: авторизация включена (user %q, ttl %d ч)", cfg.User, cfg.TTLHours)
		} else {
			a.logf("panel-auth: авторизация выключена — панель открыта всем, кто видит порт")
		}
	}
}

// state отдаёт текущее состояние для панели и для гейта в ServeHTTP.
func (a *panelAuth) state() (enabled bool, user string, ttlHours int) {
	a.reload()
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.Enabled, a.cfg.User, a.ttl()
}

func (a *panelAuth) ttl() int {
	if a.cfg.TTLHours > 0 {
		return a.cfg.TTLHours
	}
	return int(panelSessionTTL / time.Hour)
}

func (a *panelAuth) secret() []byte {
	a.mu.Lock()
	s := a.cfg.Secret
	a.mu.Unlock()
	if s == "" {
		return nil
	}
	b, err := base64.RawStdEncoding.DecodeString(s)
	if err != nil {
		return nil
	}
	return b
}

// checkPassword сверяет пароль с bcrypt-хешем. Неизвестный user тоже тратит
// время на bcrypt, чтобы по задержке нельзя было перебирать имена.
func (a *panelAuth) checkPassword(user, pass string) bool {
	a.reload()
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	if !cfg.Enabled || cfg.Hash == "" {
		return false
	}
	err := bcrypt.CompareHashAndPassword([]byte(cfg.Hash), []byte(pass))
	if subtle.ConstantTimeCompare([]byte(cfg.User), []byte(user)) != 1 {
		return false
	}
	return err == nil
}

// ---- сессии -------------------------------------------------------------

func panelMAC(secret []byte, payload string) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("pixie-panel\x00"))
	m.Write([]byte(payload))
	return m.Sum(nil)
}

// issueCookie выпускает новый cookie для текущего пользователя.
func (a *panelAuth) issueCookie() (*http.Cookie, error) {
	a.reload()
	a.mu.Lock()
	user, ttl := a.cfg.User, a.ttl()
	a.mu.Unlock()

	secret := a.secret()
	if len(secret) == 0 {
		return nil, errors.New("panel-auth: в конфиге нет secret")
	}
	nonce := make([]byte, 9)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	exp := time.Now().Add(time.Duration(ttl) * time.Hour)
	payload := fmt.Sprintf("%s|%d|%s", user, exp.Unix(),
		base64.RawURLEncoding.EncodeToString(nonce))
	mac := panelMAC(secret, payload)
	value := base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." +
		base64.RawURLEncoding.EncodeToString(mac)

	return &http.Cookie{
		Name:     panelCookieName,
		Value:    value,
		Path:     a.cookiePathOr(),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Expires:  exp,
		MaxAge:   int(time.Until(exp).Seconds()),
	}, nil
}

// sessionOK проверяет cookie. left — сколько осталось до истечения: если
// меньше половины TTL, ServeHTTP перевыпустит cookie (скользящая сессия).
func (a *panelAuth) sessionOK(r *http.Request) (user string, left time.Duration, ok bool) {
	a.reload()
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	if !cfg.Enabled || cfg.Hash == "" {
		return "", 0, false
	}
	secret := a.secret()
	if len(secret) == 0 {
		return "", 0, false
	}
	c, err := r.Cookie(panelCookieName)
	if err != nil || c.Value == "" {
		return "", 0, false
	}
	raw, sig, found := strings.Cut(c.Value, ".")
	if !found {
		return "", 0, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return "", 0, false
	}
	want, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return "", 0, false
	}
	if !hmac.Equal(want, panelMAC(secret, string(payload))) {
		return "", 0, false
	}
	user, rest, found := strings.Cut(string(payload), "|")
	if !found {
		return "", 0, false
	}
	expStr, _, found := strings.Cut(rest, "|")
	if !found {
		return "", 0, false
	}
	var exp int64
	if _, err := fmt.Sscanf(expStr, "%d", &exp); err != nil {
		return "", 0, false
	}
	expiry := time.Unix(exp, 0)
	if subtle.ConstantTimeCompare([]byte(user), []byte(cfg.User)) != 1 {
		return "", 0, false
	}
	if time.Now().After(expiry) {
		return "", 0, false
	}
	return user, time.Until(expiry), true
}

// setCookie выпускает сессию и отдаёт её клиенту. Secure выставляется, когда
// запрос пришёл по https: напрямую или через Tailscale Funnel / обратный прокси.
func (a *panelAuth) setCookie(w http.ResponseWriter, r *http.Request) error {
	c, err := a.issueCookie()
	if err != nil {
		return err
	}
	c.Secure = requestIsTLS(r)
	http.SetCookie(w, c)
	return nil
}

func (a *panelAuth) clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     panelCookieName,
		Value:    "",
		Path:     a.cookiePathOr(),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Secure:   requestIsTLS(r),
	})
}

// requestIsTLS — cookie помечается Secure, когда запрос пришёл по https
// (напрямую или через Tailscale Funnel / любой обратный прокси).
func requestIsTLS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// ---- троттлинг логина ---------------------------------------------------

// clientKey — адрес, по которому считаются неудачные попытки. Если запрос
// пришёл от локального/приватного пира и несёт X-Forwarded-For, ключом
// становится первый адрес из него: за Funnel и netsh portproxy все клиенты
// выглядят одним адресом, иначе один атакующий запирал бы владельца.
func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first, _, _ := strings.Cut(xff, ",")
			if s := strings.TrimSpace(first); s != "" {
				return s
			}
		}
	}
	return host
}

func (a *panelAuth) locked(key string) time.Duration {
	a.badMu.Lock()
	defer a.badMu.Unlock()
	f := a.bad[key]
	if f == nil {
		return 0
	}
	if time.Since(f.seen) > panelFailMemory {
		delete(a.bad, key)
		return 0
	}
	if f.n >= panelMaxFails && time.Now().Before(f.until) {
		return time.Until(f.until)
	}
	return 0
}

func (a *panelAuth) fail(key string) {
	a.badMu.Lock()
	defer a.badMu.Unlock()
	now := time.Now()
	if len(a.bad) > 4096 {
		for k, v := range a.bad {
			if now.Sub(v.seen) > panelFailMemory {
				delete(a.bad, k)
			}
		}
	}
	f := a.bad[key]
	if f == nil || now.Sub(f.seen) > panelFailMemory {
		f = &panelFails{}
		a.bad[key] = f
	}
	f.n++
	f.seen = now
	if f.n >= panelMaxFails {
		f.until = now.Add(panelLockFor)
	}
}

func (a *panelAuth) succeed(key string) {
	a.badMu.Lock()
	defer a.badMu.Unlock()
	delete(a.bad, key)
}

// ---- запись конфига -----------------------------------------------------

func randomSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawStdEncoding.EncodeToString(b), nil
}

func (a *panelAuth) save(cfg panelAuthConfig) error {
	if cfg.Secret == "" {
		s, err := randomSecret()
		if err != nil {
			return err
		}
		cfg.Secret = s
	}
	if cfg.Enabled && cfg.User == "" {
		cfg.User = "admin"
	}
	if cfg.TTLHours <= 0 {
		cfg.TTLHours = int(panelSessionTTL / time.Hour)
	}
	if cfg.TTLHours > 720 {
		cfg.TTLHours = 720
	}
	if err := os.MkdirAll(filepath.Dir(a.path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := a.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, a.path); err != nil {
		return err
	}
	_ = os.Chmod(a.path, 0o600)

	a.mu.Lock()
	a.cfg, a.stamp, a.size = panelAuthConfig{}, time.Time{}, 0
	a.mu.Unlock()
	a.reload()
	return nil
}

// configure применяет настройки безопасности из панели. current — пароль,
// который сейчас действует: менять что-либо может только тот, кто его знает.
func (a *panelAuth) configure(enabled bool, user, pass, current string, ttlHours int) error {
	a.reload()
	a.mu.Lock()
	wasEnabled, oldUser, oldHash := a.cfg.Enabled, a.cfg.User, a.cfg.Hash
	secret := a.cfg.Secret
	a.mu.Unlock()

	if wasEnabled && oldHash != "" {
		if current == "" {
			return errors.New("нужен текущий пароль")
		}
		if bcrypt.CompareHashAndPassword([]byte(oldHash), []byte(current)) != nil {
			return errors.New("текущий пароль не подходит")
		}
	}
	if !enabled && pass == "" {
		// выключение: хеш оставляем, чтобы включить обратно без нового пароля
		return a.save(panelAuthConfig{Enabled: false, User: oldUser, Hash: oldHash,
			Secret: secret, TTLHours: ttlHours})
	}

	cfg := panelAuthConfig{Enabled: true, User: strings.TrimSpace(user), Hash: oldHash,
		Secret: secret, TTLHours: ttlHours}
	if cfg.User == "" {
		cfg.User = "admin"
	}
	if pass != "" {
		if len(pass) < 8 {
			return errors.New("пароль короче 8 символов")
		}
		h, err := bcrypt.GenerateFromPassword([]byte(pass), panelBcryptCost)
		if err != nil {
			return err
		}
		cfg.Hash = string(h)
		cfg.User = strings.TrimSpace(user)
		// новый пароль рвёт все старые сессии
		s, err := randomSecret()
		if err != nil {
			return err
		}
		cfg.Secret = s
	}
	if cfg.Hash == "" {
		return errors.New("пустой пароль: сначала задайте пароль")
	}
	return a.save(cfg)
}

// setupInteractive — режим `pixie -panel-auth-setup`: читает user:password
// из stdin и записывает конфиг. Так панель можно закрыть (или разлочить
// после забытого пароля) без запуска демона.
func (a *panelAuth) setupInteractive(in io.Reader, out io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(in, 4096))
	if err != nil {
		return err
	}
	line := strings.TrimRight(string(raw), "\r\n")
	user, pass, found := strings.Cut(line, ":")
	if !found {
		return errors.New("ожидается user:password")
	}
	user = strings.TrimSpace(user)
	pass = strings.TrimSpace(pass)
	if user == "" || len(pass) < 8 {
		return errors.New("нужны непустой user и пароль от 8 символов")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pass), panelBcryptCost)
	if err != nil {
		return err
	}
	s, err := randomSecret()
	if err != nil {
		return err
	}
	if err := a.save(panelAuthConfig{Enabled: true, User: user, Hash: string(h),
		Secret: s, TTLHours: int(panelSessionTTL / time.Hour)}); err != nil {
		return err
	}
	fmt.Fprintf(out, "panel auth: включена, user=%s, файл %s (0600)\n", user, a.path)
	return nil
}

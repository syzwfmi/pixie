package vault

// auth.go — вход в веб-vault.
//
// Пароль хранится bcrypt-хешем в etc/vault.json (0600, root). После входа
// браузер получает подписанную cookie: payload = user|exp|nonce, подпись —
// HMAC-SHA256 от секрета из того же конфига. Для владельца и редактора nonce
// запоминается в таблице сессий: logout удаляет его, и украденная cookie
// перестаёт работать сразу, не дожидаясь истечения TTL. Гость остаётся
// stateless — его cookie только на чтение.
//
// Таблица живёт в памяти, поэтому рестарт демона завершает сессии владельца и
// редактора (гостя — нет). Это осознанный компромисс: хранить состояние рядом
// с vault.json ради редкого рестарта не хочется.
//
// Это не «панель»: Funnel смотрит в интернет, поэтому без пароля сервер просто
// отказывается стартовать (см. NewServer). Ошибочные попытки считаются по IP:
// 8 промахов за 5 минут — пауза 5 минут.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	authCookieName = "vault_auth"
	authMaxFails   = 8
	authLockFor    = 5 * time.Minute

	// guestName — имя в подписанной cookie для гостя. Оно намеренно не может
	// совпасть с владельцем: Auth.Valid сверяет его отдельно, а WebDAV-логин
	// (bcrypt по паролю) гостя не пустит вовсе — пароля у него нет.
	guestName = "guest"
)

// Role — кто пришёл по cookie.
type Role int

const (
	RoleNone Role = iota
	RoleOwner
	RoleGuest
	// RoleEditor — ограниченный аккаунт: правит и удаляет в корзину, но не
	// чистит её и не восстанавливает. Права — в capsOf (roles.go).
	RoleEditor
)

// Auth проверяет пароль и подписывает сессионные cookie.
type Auth struct {
	User   string
	Hash   string
	secret []byte
	// Guest разрешает вход «гостем»: чтение без права писать. Включается в
	// конфиге (guest: true), по умолчанию выключено.
	Guest bool
	// Editor — ограниченный аккаунт (EditorUser/EditorHash). Пустой — выключен.
	EditorUser string
	EditorHash string
	ttl        time.Duration

	mu    sync.Mutex
	fails map[string]*failState
	// sessions — живые сессии владельца и редактора: nonce → срок. Гость сюда
	// не попадает (его cookie stateless).
	sessions map[string]time.Time
}

type failState struct {
	count int
	until time.Time
}

// NewAuth собирает проверку пароля. ttl <= 0 — 30 дней.
func NewAuth(user, hash, secret string, ttl time.Duration) (*Auth, error) {
	if strings.TrimSpace(user) == "" || strings.TrimSpace(hash) == "" {
		return nil, errors.New("нужны user и bcrypt-хеш пароля")
	}
	if _, err := bcrypt.Cost([]byte(hash)); err != nil {
		return nil, errors.New("в конфиге не bcrypt-хеш: " + err.Error())
	}
	key := []byte(secret)
	if len(key) == 0 {
		return nil, errors.New("пустой секрет для подписи cookie")
	}
	if ttl <= 0 {
		ttl = 30 * 24 * time.Hour
	}
	return &Auth{User: user, Hash: hash, secret: key, ttl: ttl,
		fails: map[string]*failState{}, sessions: map[string]time.Time{}}, nil
}

// Check сравнивает пароль владельца.
func (a *Auth) Check(user, pass string) bool {
	return a.check(a.User, a.Hash, user, pass)
}

// CheckEditor проверяет пароль ограниченного аккаунта.
func (a *Auth) CheckEditor(user, pass string) bool {
	if a.EditorUser == "" || a.EditorHash == "" {
		return false
	}
	return a.check(a.EditorUser, a.EditorHash, user, pass)
}

// check — общая проверка: для неверного имени всё равно считает bcrypt,
// иначе по времени ответа видно, существует ли пользователь.
func (a *Auth) check(realUser, hash, user, pass string) bool {
	if !strings.EqualFold(strings.TrimSpace(user), realUser) {
		_ = bcrypt.CompareHashAndPassword([]byte(hash), []byte(pass+"\x00"))
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pass)) == nil
}

// failKey — ключ карты блокировок. Через HTTP сюда попадает только валидный
// IP (≤45 символов), но Fail/Locked публичные: не даём многомегабайтным
// ключам раздувать карту (в лаборатории 50 ключей по 900 КБ дали 43,9 МБ).
func failKey(ip string) string {
	if len(ip) > 64 {
		return ip[:64]
	}
	return ip
}

// Locked сообщает, не пора ли отдохнуть этому IP.
func (a *Auth) Locked(ip string) bool {
	ip = failKey(ip)
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.fails[ip]
	if st == nil {
		return false
	}
	if time.Now().After(st.until) {
		delete(a.fails, ip)
		return false
	}
	return st.count >= authMaxFails
}

// Fail отмечает неудачную попытку; Reset — успешную.
func (a *Auth) Fail(ip string) {
	ip = failKey(ip)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	st := a.fails[ip]
	// until у нового состояния не ноль: иначе следующая же проверка
	// «After(until)» сочла бы окно истёкшим и обнулила счётчик.
	if st == nil || now.After(st.until) {
		st = &failState{until: now.Add(authLockFor)}
		a.fails[ip] = st
	}
	st.count++
	if st.count >= authMaxFails {
		st.until = now.Add(authLockFor)
	}
	// Карта не должна расти бесконечно при переборе с разных адресов:
	// раньше условие v.count == 0 не выполнялось никогда, и записи жили вечно.
	if len(a.fails) > 1024 {
		a.pruneLocked(now)
	}
	// Жёсткий потолок на случай many-IP: даже активные записи не должны
	// съесть память. Адрес вернётся в карту при следующей неудаче, так что
	// лимит от этого не слабеет.
	for k := range a.fails {
		if len(a.fails) <= 4096 {
			break
		}
		delete(a.fails, k)
	}
}

// prune — публичная обёртка для тестов; блокировку берёт сама.
func (a *Auth) prune(now time.Time, _ int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(now)
}

// pruneLocked удаляет все записи с истёкшим сроком. Вызывается под a.mu.
func (a *Auth) pruneLocked(now time.Time) {
	for k, v := range a.fails {
		if now.After(v.until) {
			delete(a.fails, k)
		}
	}
}

// Reset сбрасывает счётчик после успешного входа.
func (a *Auth) Reset(ip string) {
	ip = failKey(ip)
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.fails, ip)
}

// Token выпускает cookie-значение для владельца.
func (a *Auth) Token(now time.Time) string { return a.tokenFor(a.User, now) }

// EditorToken выпускает cookie ограниченному аккаунту.
func (a *Auth) EditorToken(now time.Time) string {
	if a.EditorUser == "" {
		return ""
	}
	return a.tokenFor(a.EditorUser, now)
}

// GuestToken выпускает cookie только для чтения. Пустая строка — если гостевой
// вход выключен в конфиге.
func (a *Auth) GuestToken(now time.Time) string {
	if !a.Guest {
		return ""
	}
	return a.tokenFor(guestName, now)
}

func (a *Auth) tokenFor(name string, now time.Time) string {
	exp := now.Add(a.ttl).Unix()
	nonce := make([]byte, 8)
	_, _ = rand.Read(nonce)
	id := hex.EncodeToString(nonce)
	// Гость — stateless: отзывать нечего, таблицу им не засоряем.
	if name != guestName {
		a.mu.Lock()
		a.sessions[id] = time.Unix(exp, 0)
		a.pruneSessionsLocked(now)
		a.mu.Unlock()
	}
	payload := strings.Join([]string{name, strconv.FormatInt(exp, 10), id}, "|")
	sig := a.sign(payload)
	return b64([]byte(payload)) + "." + b64(sig)
}

// pruneSessionsLocked убирает истёкшие сессии и держит потолок: входов
// немного, но цикл «логин-логин-логин» не должен растить карту бесконечно.
// Вызывается под a.mu.
func (a *Auth) pruneSessionsLocked(now time.Time) {
	for k, exp := range a.sessions {
		if !now.Before(exp) {
			delete(a.sessions, k)
		}
	}
	for k := range a.sessions {
		if len(a.sessions) <= 4096 {
			break
		}
		delete(a.sessions, k)
	}
}

// sessionAlive проверяет, что nonce из cookie ещё не отозван.
func (a *Auth) sessionAlive(id string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.sessions[id]
	if !ok {
		return false
	}
	if !now.Before(exp) {
		delete(a.sessions, id)
		return false
	}
	return true
}

// Revoke отзывает сессию из предъявленной cookie. Подпись проверяется, чтобы
// чужой cookie нельзя было «разлогинить» подделкой payload.
func (a *Auth) Revoke(tok string) {
	dot := strings.LastIndex(tok, ".")
	if dot <= 0 {
		return
	}
	payload, err1 := unb64(tok[:dot])
	sig, err2 := unb64(tok[dot+1:])
	if err1 != nil || err2 != nil {
		return
	}
	if !hmac.Equal(sig, a.sign(string(payload))) {
		return
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 3 {
		return
	}
	a.mu.Lock()
	delete(a.sessions, parts[2])
	a.mu.Unlock()
}

// Valid проверяет подпись, срок и роль.
func (a *Auth) Valid(tok string, now time.Time) (Role, bool) {
	dot := strings.LastIndex(tok, ".")
	if dot <= 0 {
		return RoleNone, false
	}
	payload, err1 := unb64(tok[:dot])
	sig, err2 := unb64(tok[dot+1:])
	if err1 != nil || err2 != nil {
		return RoleNone, false
	}
	if !hmac.Equal(sig, a.sign(string(payload))) {
		return RoleNone, false
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 3 {
		return RoleNone, false
	}
	var role Role
	switch {
	case strings.EqualFold(parts[0], a.User):
		role = RoleOwner
	case a.Guest && parts[0] == guestName:
		role = RoleGuest
	case a.EditorUser != "" && strings.EqualFold(parts[0], a.EditorUser):
		role = RoleEditor
	default:
		return RoleNone, false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return RoleNone, false
	}
	if now.Unix() >= exp {
		return RoleNone, false
	}
	// Владелец и редактор живут только пока nonce есть в таблице: logout его
	// удаляет. Гость stateless — проверка подписи и срока уже всё сказала.
	if role != RoleGuest && !a.sessionAlive(parts[2], now) {
		return RoleNone, false
	}
	return role, true
}

func (a *Auth) sign(payload string) []byte {
	m := hmac.New(sha256.New, a.secret)
	m.Write([]byte(payload))
	return m.Sum(nil)
}

// bcryptValidate проверяет, что строка — корректный bcrypt-хеш.
func bcryptValidate(hash string) error {
	_, err := bcrypt.Cost([]byte(hash))
	return err
}

// RoleName — человекочитаемое имя роли для лога и ответов API.
func RoleName(r Role) string {
	switch r {
	case RoleOwner:
		return "владелец"
	case RoleEditor:
		return "редактор"
	case RoleGuest:
		return "гость"
	}
	return "нет входа"
}

// HashPassword считает bcrypt-хеш для -setup.
func HashPassword(pass string) (string, error) {
	if len(pass) < 8 {
		return "", errors.New("пароль короче 8 символов")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pass), 12)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

// NewSecret — случайный секрет подписи для -setup.
func NewSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return b64(b), nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func unb64(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

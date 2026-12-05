package vault

// audit_fixes_test.go — регрессии по второму handoff (03.12.2026):
// детали /healthz только владельцу, ошибки путей — 4xx без пути ФС,
// DAV слушает только петлю, ключ блокировки не длиннее 64 байт.

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustParseURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestHealthzHidesDetailsFromGuest(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })

	resp, err := c.PostForm(ts.URL+"/guest", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("гостевой вход: %d", resp.StatusCode)
	}

	code, body := get(t, c, ts.URL+"/healthz")
	if code != http.StatusOK || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("healthz гостя: %d %s", code, body)
	}
	for _, leak := range []string{"root", "notes", "version", "editor", "guest", "Obsidian"} {
		if strings.Contains(body, leak) {
			t.Fatalf("гостю healthz выдаёт %q: %s", leak, body)
		}
	}
}

func TestHealthzHidesDetailsFromEditor(t *testing.T) {
	ts, c, _ := editorServer(t)
	code, body := get(t, c, ts.URL+"/healthz")
	if code != http.StatusOK || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("healthz редактора: %d %s", code, body)
	}
	for _, leak := range []string{"root", "notes", "version", "editor", "guest", "Obsidian"} {
		if strings.Contains(body, leak) {
			t.Fatalf("редактору healthz выдаёт %q: %s", leak, body)
		}
	}
}
func TestBadPathAnswers4xxWithoutFSPath(t *testing.T) {
	ts, c, dir := startTestServer(t, nil)
	login(t, ts, c)

	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("секрет"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.md")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("симлинки недоступны: " + err.Error())
	}

	// Симлинк наружу: раньше Read отдавал ErrBadPath, а обработчик — 500 с
	// текстом ошибки (в нём мог быть путь ФС).
	code, body := get(t, c, ts.URL+"/n/link.md")
	if code != http.StatusBadRequest && code != http.StatusNotFound {
		t.Fatalf("симлинк наружу: код %d (ждали 400/404), тело: %s", code, body)
	}
	if strings.Contains(body, outside) || strings.Contains(body, "/etc/") || strings.Contains(body, "/var/") {
		t.Fatalf("в ответе путь ФС: %s", body)
	}

	// Обход пути в формах корзины: тоже 4xx и без пути.
	for _, route := range []string{"/purge", "/restore"} {
		code, body := postForm(t, c, ts.URL+route, url.Values{"path": {"../../etc/passwd"}})
		if code != http.StatusBadRequest && code != http.StatusNotFound {
			t.Fatalf("%s с обходом пути: код %d (ждали 400/404), тело: %s", route, code, body)
		}
		if strings.Contains(body, "/etc/") || strings.Contains(body, "/var/") {
			t.Fatalf("%s отдал путь ФС: %s", route, body)
		}
	}
}

func TestCheckDAVListenLoopbackOnly(t *testing.T) {
	ok := []string{
		"127.0.0.1:8091",
		"[::1]:8091",
		"localhost:8091",
	}
	for _, addr := range ok {
		if err := checkDAVListen(addr); err != nil {
			t.Errorf("checkDAVListen(%q) = %v, ждали nil", addr, err)
		}
	}
	bad := []string{
		"192.168.1.10:8091",
		"0.0.0.0:8091",
		"[::]:8091",
		":8091",
		"example.com:8091",
		"127.0.0.1", // без порта
	}
	for _, addr := range bad {
		if err := checkDAVListen(addr); err == nil {
			t.Errorf("checkDAVListen(%q) = nil, ждали ошибку", addr)
		}
	}
}

func TestLockoutKeyLengthCapped(t *testing.T) {
	a, err := NewAuth("u", "$2a$10$abcdefghijklmnopqrstuuJ1rM0eM4m3hVvQv9nQf3GJ0qD0M1m2S", "secret", time.Hour)
	if err != nil {
		t.Skipf("тестовый хеш не подошёл: %v", err)
	}
	long := strings.Repeat("a", 900_000)
	for i := 0; i < 50; i++ {
		a.Fail(long)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.fails) > 4096 {
		t.Fatalf("карта блокировок: %d записей", len(a.fails))
	}
	for k := range a.fails {
		if len(k) > 64 {
			t.Fatalf("ключ блокировки длиной %d", len(k))
		}
	}
}

func TestLogoutRevokesSession(t *testing.T) {
	a, err := NewAuth("u", "$2a$10$abcdefghijklmnopqrstuuJ1rM0eM4m3hVvQv9nQf3GJ0qD0M1m2S", "secret", time.Hour)
	if err != nil {
		t.Skipf("тестовый хеш не подошёл: %v", err)
	}
	now := time.Now()
	tok := a.Token(now)
	if _, ok := a.Valid(tok, now); !ok {
		t.Fatal("свежая сессия не проходит проверку")
	}
	a.Revoke(tok)
	if _, ok := a.Valid(tok, now); ok {
		t.Fatal("после Revoke cookie всё ещё валидна")
	}
	// Подделка не должна отзывать чужую сессию: подпись не сходится.
	other := a.Token(now)
	a.Revoke(other + "x")
	if _, ok := a.Valid(other, now); !ok {
		t.Fatal("поддельная cookie отозвала настоящую сессию")
	}
	// Гость остаётся stateless.
	a.Guest = true
	gt := a.GuestToken(now)
	a.Revoke(gt)
	if role, ok := a.Valid(gt, now); !ok || role != RoleGuest {
		t.Fatal("гостевая cookie перестала работать после Revoke")
	}
}

func TestLogoutHTTPDropsOldCookie(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	var val string
	for _, ck := range c.Jar.Cookies(mustParseURL(t, ts.URL)) {
		if ck.Name == authCookieName {
			val = ck.Value
		}
	}
	if val == "" {
		t.Fatal("после входа нет сессионной cookie")
	}

	if code, _ := postForm(t, c, ts.URL+"/logout", url.Values{}); code != http.StatusSeeOther {
		t.Fatalf("logout: %d", code)
	}

	// Старая cookie, скопированная до выхода, больше не даёт писать.
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/save",
		strings.NewReader(url.Values{"path": {"Заметка.md"}, "content": {"x"}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: val})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("сохранение со старой cookie: %d, ждали 401", resp.StatusCode)
	}
}

func TestSessionsMapBounded(t *testing.T) {
	a, err := NewAuth("u", "$2a$10$abcdefghijklmnopqrstuuJ1rM0eM4m3hVvQv9nQf3GJ0qD0M1m2S", "secret", time.Hour)
	if err != nil {
		t.Skipf("тестовый хеш не подошёл: %v", err)
	}
	now := time.Now()
	for i := 0; i < 5000; i++ {
		a.Token(now)
	}
	a.mu.Lock()
	n := len(a.sessions)
	a.mu.Unlock()
	if n > 4096 {
		t.Fatalf("таблица сессий выросла до %d", n)
	}
}

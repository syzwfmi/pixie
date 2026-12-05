package vault

// security_test.go — регрессии по находкам аудита 03.12.2026: XSS в ветке
// несуществующей wiki-ссылки, детали /healthz, утечка XFF, переполнение
// карты lockout, safeNext с обратным слэшем.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWikiMissEscapesTitle(t *testing.T) {
	v, _ := newTestVault(t)
	r := NewRenderer(v, "")
	out, err := r.Markdown(`[[x" autofocus onfocus="alert(1)//]]`, "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, `onfocus="alert(1)`) {
		t.Fatalf("кавычка из title не экранирована:\n%s", out)
	}
	if !strings.Contains(out, "wl missing") {
		t.Fatalf("ветка vaultmiss пропала:\n%s", out)
	}
	if !strings.Contains(out, "&quot;") {
		t.Fatalf("ожидали экранированную кавычку:\n%s", out)
	}
}

func TestHealthzHidesDetailsFromGuests(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)

	// Без входа — только {"ok":true}, без путей, числа заметок и версии.
	code, body := get(t, c, ts.URL+"/healthz")
	if code != http.StatusOK || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("healthz: %d %s", code, body)
	}
	for _, leak := range []string{"root", "notes", "version", "editor", "guest", "Obsidian"} {
		if strings.Contains(body, leak) {
			t.Fatalf("без входа healthz выдаёт %q: %s", leak, body)
		}
	}

	// Вошедшему полноценный ответ остаётся (им нужен мониторинг).
	login(t, ts, c)
	code, body = get(t, c, ts.URL+"/healthz")
	if code != http.StatusOK || !strings.Contains(body, `"notes"`) {
		t.Fatalf("после входа healthz: %d %s", code, body)
	}
}

func TestClientIPIgnoresForgedXFF(t *testing.T) {
	mk := func(remote, xff string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", bytes.NewReader(nil))
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	// LAN-клиент подделал заголовок — верим только RemoteAddr.
	if got := clientIP(mk("192.168.1.65:1234", "198.51.100.77")); got != "192.168.1.65" {
		t.Fatalf("LAN: %q", got)
	}
	// Funnel/tailscale приходят с петли — там XFF настоящий.
	if got := clientIP(mk("127.0.0.1:1234", "198.51.100.77")); got != "198.51.100.77" {
		t.Fatalf("петля: %q", got)
	}
	// Мусор в XFF не ломает и не подставляется.
	if got := clientIP(mk("127.0.0.1:1234", "не-адрес")); got != "127.0.0.1" {
		t.Fatalf("мусор: %q", got)
	}
}

func TestForwardedProtoIgnoresForgedHeader(t *testing.T) {
	mk := func(remote, xfp string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", bytes.NewReader(nil))
		r.RemoteAddr = remote
		if xfp != "" {
			r.Header.Set("X-Forwarded-Proto", xfp)
		}
		return r
	}
	if !isSecureRequest(mk("127.0.0.1:1", "https")) {
		t.Fatal("петля + https должен считаться secure")
	}
	if isSecureRequest(mk("192.168.1.65:1", "https")) {
		t.Fatal("LAN не должен получать Secure cookie по подделанному заголовку")
	}
}

func TestLockoutMapBounded(t *testing.T) {
	a, err := NewAuth("u", "$2a$10$abcdefghijklmnopqrstuuJ1rM0eM4m3hVvQv9nQf3GJ0qD0M1m2S", "secret", time.Hour)
	if err != nil {
		t.Skipf("тестовый хеш не подошёл: %v", err)
	}
	for i := 0; i < 5000; i++ {
		a.Fail("10.0." + itoa(i/256) + "." + itoa(i%256))
	}
	a.mu.Lock()
	n := len(a.fails)
	a.mu.Unlock()
	if n > 4096 {
		t.Fatalf("карта lockout выросла до %d", n)
	}
}

func TestLockoutDropsExpiredEntries(t *testing.T) {
	a, err := NewAuth("u", "$2a$10$abcdefghijklmnopqrstuuJ1rM0eM4m3hVvQv9nQf3GJ0qD0M1m2S", "secret", time.Hour)
	if err != nil {
		t.Skipf("тестовый хеш не подошёл: %v", err)
	}
	a.mu.Lock()
	a.fails["10.1.1.1"] = &failState{count: 1, until: time.Now().Add(-time.Hour)}
	a.mu.Unlock()
	// Чистка срабатывает при большом размере карты; проверим саму функцию.
	a.prune(time.Now(), 0)
	a.mu.Lock()
	_, alive := a.fails["10.1.1.1"]
	a.mu.Unlock()
	if alive {
		t.Fatal("просроченная запись не удалена")
	}
}

func TestSafeNextRejectsBackslash(t *testing.T) {
	for _, bad := range []string{`/\evil.example`, `\\evil.example`, `/\evil.example/x`} {
		if got := safeNext(bad, "/vault"); got != "" {
			t.Fatalf("safeNext(%q)=%q, ждали пусто", bad, got)
		}
	}
}
func TestLogoutAndGuestRejectGET(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })
	login(t, ts, c)

	// Чужой сайт не должен уметь разлогинить или подменить cookie GET-запросом.
	if code, _ := get(t, c, ts.URL+"/logout"); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /logout: %d", code)
	}
	if code, _ := get(t, c, ts.URL+"/guest"); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /guest: %d", code)
	}
	// POST по-прежнему работает.
	if code, _ := postForm(t, c, ts.URL+"/logout", nil); code != http.StatusSeeOther {
		t.Fatalf("POST /logout: %d", code)
	}
	if code, _ := postForm(t, c, ts.URL+"/guest", nil); code != http.StatusSeeOther {
		t.Fatalf("POST /guest: %d", code)
	}
}

func TestSecurityHeadersPresent(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	resp, err := c.Get(ts.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "nonce-") {
		t.Fatalf("CSP: %q", csp)
	}
	if !strings.Contains(csp, "object-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("CSP без нужных директив: %q", csp)
	}
	// HSTS — только по https; в тесте соединение http.
	if h := resp.Header.Get("Strict-Transport-Security"); h != "" {
		t.Fatalf("HSTS в http-ответе: %q", h)
	}
}

func TestInlineScriptsCarryNonce(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)
	// Инлайновые скрипты живут на странице заметки (сайдбар, вложения).
	resp, err := c.Get(ts.URL + "/n/" + escapePath("Заметка.md"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := make([]byte, 0, 4096)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}
	s := string(body)
	if !strings.Contains(s, `<script nonce="`) {
		t.Fatal("у инлайновых скриптов нет nonce")
	}
	if strings.Contains(s, "<script>") {
		t.Fatal("остался инлайновый скрипт без nonce")
	}
}

package panel

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestPanelAuth покрывает конфиг пароля панели: setup, cookie, смену пароля,
// троттлинг и fail closed на битом файле.
func TestPanelAuth(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "panel-auth.json")

	a := newPanelAuth(path, func(string, ...any) {})

	if en, _, _ := a.state(); !en {
		t.Fatal("no file must fail closed (panel locked, not open)")
	}
	if a.checkPassword("admin", "secret1234") {
		t.Fatal("no file: password accepted")
	}

	if err := a.setupInteractive(strings.NewReader("admin:secret1234\n"), os.Stdout); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("config perm = %o, want 600", st.Mode().Perm())
		}
	}
	if en, user, ttl := a.state(); !en || user != "admin" || ttl != 12 {
		t.Fatalf("state after setup = %v %q %d", en, user, ttl)
	}

	if !a.checkPassword("admin", "secret1234") {
		t.Fatal("right password rejected")
	}
	if a.checkPassword("admin", "nope") || a.checkPassword("root", "secret1234") {
		t.Fatal("wrong credentials accepted")
	}

	// cookie
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/panel/", nil)
	if err := a.setCookie(w, r); err != nil {
		t.Fatalf("setCookie: %v", err)
	}
	var cookie string
	for _, c := range w.Result().Cookies() {
		if c.Name != panelCookieName {
			continue
		}
		cookie = c.Value
		if !c.HttpOnly {
			t.Error("cookie must be HttpOnly")
		}
		if c.Path != "/panel" {
			t.Errorf("cookie path = %q", c.Path)
		}
		if c.SameSite != http.SameSiteLaxMode {
			t.Errorf("cookie SameSite = %v", c.SameSite)
		}
	}
	if cookie == "" {
		t.Fatal("no cookie issued")
	}

	withCookie := func(v string) *http.Request {
		r := httptest.NewRequest("GET", "/panel/", nil)
		r.AddCookie(&http.Cookie{Name: panelCookieName, Value: v})
		return r
	}

	user, left, ok := a.sessionOK(withCookie(cookie))
	if !ok || user != "admin" || left < 11*time.Hour {
		t.Fatalf("session invalid: %v %q %s", ok, user, left)
	}
	// подделка подписи
	if _, _, ok := a.sessionOK(withCookie(cookie[:len(cookie)-2] + "aa")); ok {
		t.Fatal("tampered cookie accepted")
	}

	// смена пароля требует текущий
	if a.configure(true, "admin", "newpass123", "", 12) == nil {
		t.Fatal("password changed without current password")
	}
	if a.configure(true, "admin", "newpass123", "wrong", 12) == nil {
		t.Fatal("password changed with wrong current password")
	}
	if err := a.configure(true, "admin", "newpass123", "secret1234", 12); err != nil {
		t.Fatalf("change password: %v", err)
	}
	if !a.checkPassword("admin", "newpass123") {
		t.Fatal("new password rejected")
	}
	if _, _, ok := a.sessionOK(withCookie(cookie)); ok {
		t.Fatal("old session survived password change")
	}

	// выключение и включение без нового пароля
	if err := a.configure(false, "admin", "", "newpass123", 12); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if en, _, _ := a.state(); en {
		t.Fatal("still enabled")
	}
	if err := a.configure(true, "admin", "", "", 12); err != nil {
		t.Fatalf("enable without new password: %v", err)
	}
	if !a.checkPassword("admin", "newpass123") {
		t.Fatal("hash lost on toggle")
	}

	if a.configure(true, "admin", "123", "newpass123", 12) == nil {
		t.Fatal("short password accepted")
	}

	// троттлинг
	for i := 0; i < panelMaxFails; i++ {
		a.fail("1.2.3.4")
	}
	if a.locked("1.2.3.4") == 0 {
		t.Fatal("not locked after max fails")
	}
	if a.locked("5.6.7.8") != 0 {
		t.Fatal("other address locked")
	}
	a.succeed("1.2.3.4")
	if a.locked("1.2.3.4") != 0 {
		t.Fatal("still locked after success")
	}

	// битый файл — fail closed (state кэшируется по mtime + размеру)
	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if en, _, _ := a.state(); !en {
		t.Fatal("broken config opened the panel")
	}
	if a.checkPassword("admin", "newpass123") {
		t.Fatal("broken config still accepts the old password")
	}
}

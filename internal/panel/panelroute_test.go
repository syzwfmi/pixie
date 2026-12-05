package panel

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testPanel — панель без пароля и без служб: тестам важна только маршрутизация.
// «Без пароля» задаётся явно (enabled:false в файле): отсутствие файла теперь
// означает fail closed, а не открытую панель.
func testPanel(t *testing.T, path string) *Panel {
	t.Helper()
	authPath := filepath.Join(t.TempDir(), "panel-auth.json")
	if err := os.WriteFile(authPath, []byte(`{"enabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return New(Options{
		PanelAuthPath: authPath,
		PanelPath:     path,
	})
}

// TestPanelDecoy — всё, кроме адреса панели, отдаёт заглушку с глазом: ни
// формы входа, ни JSON, ни намёка на админку.
func TestPanelDecoy(t *testing.T) {
	const base = "/panel/youthoughtitwasgone"
	p := testPanel(t, base)

	for _, path := range []string{
		"/",
		"/panel",
		"/panel/",
		"/panel/login",
		"/panel/api/status",
		"/panel/api/login",
		"/index.html",
		"/robots.txt",
		base + "x",
	} {
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))

		if w.Code != http.StatusOK {
			t.Errorf("%s: code = %d, want 200", path, w.Code)
			continue
		}
		body := w.Body.String()
		if !strings.Contains(body, `id="eye"`) {
			t.Errorf("%s: не заглушка (нет canvas)", path)
		}
		if strings.Contains(body, "pixie panel") || strings.Contains(body, "panelCookie") ||
			strings.Contains(body, "api/login") {
			t.Errorf("%s: заглушка выдаёт панель", path)
		}
		if got := w.Header().Get("X-Robots-Tag"); got != "noindex, nofollow" {
			t.Errorf("%s: X-Robots-Tag = %q", path, got)
		}
		if !strings.Contains(body, `href="/vault"`) {
			t.Errorf("%s: под глазом нет ссылки на /vault", path)
		}
	}

	// Не-GET на чужой путь — обычный 404, а не страница.
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/panel/api/action", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("POST на чужой путь: code = %d, want 404", w.Code)
	}
}

// TestDecoyHandlerOnlyDecoy — листенер для Funnel отдаёт глаз на любом пути,
// включая секретный адрес панели: снаружи панели не видно.
func TestDecoyHandlerOnlyDecoy(t *testing.T) {
	const base = "/panel/youthoughtitwasgone"
	p := testPanel(t, base)
	h := p.DecoyHandler()

	for _, path := range []string{
		"/", "/vault", "/dav/", "/panel/", base + "/", base + "/api/status",
		"/n/заметка.md", "/random/path",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("%s: code = %d, want 200", path, w.Code)
			continue
		}
		body := w.Body.String()
		if !strings.Contains(body, `id="eye"`) || !strings.Contains(body, `href="/vault"`) {
			t.Errorf("%s: ожидалась заглушка со ссылкой на /vault", path)
		}
		if strings.Contains(body, "pixie panel") || strings.Contains(body, "api/status") {
			t.Errorf("%s: листенер заглушки выдаёт панель", path)
		}
	}
}

// TestPanelSecretPath — по своему адресу панель работает как раньше.
func TestPanelSecretPath(t *testing.T) {
	const base = "/panel/youthoughtitwasgone"
	p := testPanel(t, base)

	// base без слэша — постоянный редирект на base/.
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, base, nil))
	if w.Code != http.StatusMovedPermanently {
		t.Fatalf("%s: code = %d, want 301", base, w.Code)
	}
	if loc := w.Header().Get("Location"); loc != base+"/" {
		t.Fatalf("%s: Location = %q", base, loc)
	}

	// base/ — сама панель.
	w = httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, base+"/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%s/: code = %d", base, w.Code)
	}
	if !strings.Contains(w.Body.String(), "pixie panel") {
		t.Fatalf("%s/: не страница панели", base)
	}

	// base/api/... — API.
	w = httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, base+"/api/status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%s/api/status: code = %d", base, w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("%s/api/status: Content-Type = %q", base, ct)
	}
	if !strings.Contains(w.Body.String(), `"hostname"`) {
		t.Fatalf("%s/api/status: не JSON статуса", base)
	}

	// Включаем пароль: без него форма входа не нужна и login редиректит.
	if err := p.auth.configure(true, "admin", "secret1234", "", 12); err != nil {
		t.Fatalf("configure: %v", err)
	}

	// Страница входа — по base/login.
	w = httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, base+"/login", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%s/login: code = %d", base, w.Code)
	}
	if !strings.Contains(w.Body.String(), `action="api/login"`) {
		t.Fatalf("%s/login: форма входа не на относительный путь", base)
	}

	// Без сессии сама панель уводит на base/login, а не на /panel/login.
	w = httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, base+"/", nil))
	if w.Code != http.StatusFound {
		t.Fatalf("%s/: code = %d, want 302", base, w.Code)
	}
	if loc := w.Header().Get("Location"); loc != base+"/login" {
		t.Fatalf("%s/: Location = %q", base, loc)
	}

	// Чужой путь по-прежнему заглушка, даже когда пароль включён.
	w = httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/panel/", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="eye"`) {
		t.Fatalf("/panel/: ожидалась заглушка, code = %d", w.Code)
	}
}

// TestPanelPathNormalize — -panel-path принимает и «panel/x», и хвостовой слэш.
func TestPanelPathNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"":                            defaultPanelPath,
		"/":                           defaultPanelPath,
		"panel/x":                     "/panel/x",
		"/panel/x/":                   "/panel/x",
		"/panel/youthoughtitwasgone/": "/panel/youthoughtitwasgone",
	} {
		if got := normalizeBase(in); got != want {
			t.Errorf("normalizeBase(%q) = %q, want %q", in, got, want)
		}
	}
	if p := testPanel(t, "/panel/x/"); p.BasePath() != "/panel/x" {
		t.Errorf("BasePath = %q", p.BasePath())
	}
	// cookie скоупится на адрес панели, а не на /panel вообще.
	if p := testPanel(t, "/panel/x"); p.auth.cookiePathOr() != "/panel/x" {
		t.Errorf("cookie path = %q", p.auth.cookiePathOr())
	}
}

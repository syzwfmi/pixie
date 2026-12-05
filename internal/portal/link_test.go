package portal

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testLinkRunner — Runner с валидным конфигом во временном каталоге.
func testLinkRunner(t *testing.T) *Runner {
	t.Helper()
	path := filepath.Join(t.TempDir(), "portal.json")
	cfg := `{"enabled":true,"host":"a.pinggy.io","key_file":"/tmp/k","forwards":[{"local":"127.0.0.1:8090"}]}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := NewRunner(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// linkGET — запрос к обработчику с петлевого адреса.
func linkGET(h http.Handler, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "203.0.113.7:5555"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestLinkServesCurrentURL(t *testing.T) {
	r := testLinkRunner(t)
	r.setState(func(s *State) { s.URL = "https://abc.a.pinggy.link"; s.Connected = true })
	h := r.linkHandler(&linkLimiter{})

	w := linkGET(h, http.MethodGet, "/")
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", w.Code)
	}
	if got := w.Body.String(); got != "https://abc.a.pinggy.link\n" {
		t.Fatalf("body = %q", got)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("Content-Type = %q", ct)
	}
	for k, want := range map[string]string{
		"Cache-Control":           "no-store",
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'",
		"X-Frame-Options":         "DENY",
	} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}

	// HEAD обрабатывается тем же путём; тело отсекает net/http (httptest его
	// не отсекает), поэтому здесь проверяем только код.
	if w = linkGET(h, http.MethodHead, "/"); w.Code != http.StatusOK {
		t.Fatalf("HEAD: code = %d", w.Code)
	}
}

func TestLinkNoURL(t *testing.T) {
	r := testLinkRunner(t)
	h := r.linkHandler(&linkLimiter{})
	w := linkGET(h, http.MethodGet, "/")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d, want 503", w.Code)
	}
	if !strings.Contains(w.Body.String(), "нет ссылки") {
		t.Fatalf("body = %q", w.Body.String())
	}

	// Ссылка от прошлого сеанса со снятой связностью не отдаётся.
	r.setState(func(s *State) { s.URL = "https://old.a.pinggy.link"; s.Connected = false })
	w = linkGET(h, http.MethodGet, "/")
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "old") {
		t.Fatalf("устаревшая ссылка: code = %d, body = %q", w.Code, w.Body.String())
	}
}

func TestLinkStateJSONHasNoSecrets(t *testing.T) {
	r := testLinkRunner(t)
	r.setState(func(s *State) {
		s.URL = "https://abc.a.pinggy.link"
		s.Connected = true
		s.Via = "sshtun"
		s.Forwards = []string{"0.0.0.0:1234 -> 127.0.0.1:8090"}
		s.Error = "секрет"
	})
	h := r.linkHandler(&linkLimiter{})
	w := linkGET(h, http.MethodGet, "/state.json")
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d", w.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("лишние поля: %v", got)
	}
	for _, k := range []string{"url", "connected", "updated"} {
		if _, ok := got[k]; !ok {
			t.Errorf("нет поля %q", k)
		}
	}
	body := w.Body.String()
	for _, bad := range []string{"sshtun", "8090", "секрет", "socks", "auth_pass", "key_file"} {
		if strings.Contains(body, bad) {
			t.Errorf("в state.json утекло %q: %s", bad, body)
		}
	}
}

func TestLinkRejectsOtherPathsAndMethods(t *testing.T) {
	r := testLinkRunner(t)
	h := r.linkHandler(&linkLimiter{})

	for _, p := range []string{"/abc", "/state.json/", "/.", "/../portal.json"} {
		if w := linkGET(h, http.MethodGet, p); w.Code != http.StatusNotFound {
			t.Errorf("GET %s: code = %d, want 404", p, w.Code)
		}
	}
	w := linkGET(h, http.MethodPost, "/")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: code = %d, want 405", w.Code)
	}
	if got := w.Header().Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("Allow = %q", got)
	}
}

func TestLinkRateLimit(t *testing.T) {
	r := testLinkRunner(t)
	r.setState(func(s *State) { s.URL = "https://abc.a.pinggy.link"; s.Connected = true })
	h := r.linkHandler(&linkLimiter{})
	for i := 0; i < linkRateMax; i++ {
		if w := linkGET(h, http.MethodGet, "/"); w.Code != http.StatusOK {
			t.Fatalf("запрос %d: code = %d", i+1, w.Code)
		}
	}
	w := linkGET(h, http.MethodGet, "/")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("после лимита: code = %d, want 429", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("нет Retry-After")
	}
}

func TestLinkServerListensOnlyOnGivenAddr(t *testing.T) {
	r := testLinkRunner(t)
	r.setState(func(s *State) { s.URL = "https://abc.a.pinggy.link"; s.Connected = true })
	s, err := newLinkServer(r, Config{LinkListen: "127.0.0.1:0", LinkPath: "/p/0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	resp, err := http.Get("http://" + s.ln.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "https://abc.a.pinggy.link\n" {
		t.Fatalf("code = %d, body = %q", resp.StatusCode, body)
	}
}

func TestLinkValidate(t *testing.T) {
	base := Config{
		Enabled: true, Host: "a.pinggy.io", KeyFile: "/tmp/k",
		Forwards: []Forward{{Local: "127.0.0.1:8090"}},
	}
	bad := []Config{
		{LinkListen: "127.0.0.1:8093"},                                     // без пути
		{LinkPath: "/p/0123456789abcdef"},                                  // без адреса
		{LinkListen: "192.168.1.10:8093", LinkPath: "/p/0123456789abcdef"}, // не петля
		{LinkListen: "0.0.0.0:8093", LinkPath: "/p/0123456789abcdef"},      // не петля
		{LinkListen: "127.0.0.1:8093", LinkPath: "/p/short"},               // короткий
		{LinkListen: "127.0.0.1:8093", LinkPath: "/p/0123456789abcdef/"},   // хвостовой /
		{LinkListen: "127.0.0.1:8093", LinkPath: "/p/../0123456789abcdef"}, // ..
		{LinkListen: "127.0.0.1:8093", LinkPath: "/p/0123456789abcde f"},   // пробел
		{LinkListen: "127.0.0.1", LinkPath: "/p/0123456789abcdef"},         // без порта
	}
	for i := range bad {
		c := base
		c.LinkListen = bad[i].LinkListen
		c.LinkPath = bad[i].LinkPath
		if err := c.Validate(); err == nil {
			t.Errorf("кейс %d (%q, %q): ожидалась ошибка", i, c.LinkListen, c.LinkPath)
		}
	}

	good := []Config{
		{LinkListen: "127.0.0.1:8093", LinkPath: "/p/0123456789abcdef"},
		{LinkListen: "localhost:8093", LinkPath: "/p/a/b/c/0123456789abcdef"},
		{LinkListen: "[::1]:8093", LinkPath: "/p/0123456789abcdef"},
	}
	for i := range good {
		c := base
		c.LinkListen = good[i].LinkListen
		c.LinkPath = good[i].LinkPath
		if err := c.Validate(); err != nil {
			t.Errorf("кейс %d (%q): %v", i, c.LinkListen, err)
		}
	}

	// link_public_base: полный URL собирается без двойного слэша.
	c := base
	c.LinkListen, c.LinkPath, c.LinkPublicBase = "127.0.0.1:8093", "/p/0123456789abcdef", "https://phone.tailnet.ts.net/"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := c.LinkURL(); got != "https://phone.tailnet.ts.net/p/0123456789abcdef" {
		t.Fatalf("LinkURL = %q", got)
	}
	c.LinkPublicBase = "ftp://x"
	if err := c.Validate(); err == nil {
		t.Error("link_public_base ftp://x: ожидалась ошибка")
	}
}

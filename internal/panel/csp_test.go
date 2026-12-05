package panel

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// TestCSPNonceScripts — 'unsafe-inline' в script-src больше не выдаётся:
// у каждого инлайнового скрипта (страница панели и заглушка) должен быть
// nonce, совпадающий с заголовком CSP, иначе браузер скрипт не выполнит.
func TestCSPNonceScripts(t *testing.T) {
	const base = "/panel/youthoughtitwasgone"
	p := testPanel(t, base)

	nonceRe := regexp.MustCompile(`script-src 'nonce-([^']+)'`)
	seen := map[string]bool{}
	for _, path := range []string{base + "/", "/"} {
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: code = %d, want 200", path, w.Code)
		}
		csp := w.Header().Get("Content-Security-Policy")
		if strings.Contains(csp, "script-src 'unsafe-inline'") {
			t.Fatalf("%s: script-src всё ещё unsafe-inline: %s", path, csp)
		}
		m := nonceRe.FindStringSubmatch(csp)
		if m == nil {
			t.Fatalf("%s: в CSP нет nonce: %s", path, csp)
		}
		nonce := m[1]
		if seen[nonce] {
			t.Fatalf("%s: nonce повторяется между запросами: %q", path, nonce)
		}
		seen[nonce] = true
		body := w.Body.String()
		if !strings.Contains(body, `nonce="`+nonce+`"`) {
			t.Fatalf("%s: в HTML нет nonce=%q", path, nonce)
		}
		if strings.Contains(body, "{{nonce}}") {
			t.Fatalf("%s: плейсхолдер {{nonce}} не заменён", path)
		}
	}
}

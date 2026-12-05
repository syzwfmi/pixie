package panel

// autofill_test.go — защита от автозаполнения браузера: в поля SOCKS не должна
// попадать пара входа в саму панель (admin + её пароль).

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// panelWithAuth — панель с известным паролем и токеном для API.
func panelWithAuth(t *testing.T, dir string) *Panel {
	t.Helper()
	authPath := filepath.Join(dir, "panel-auth.json")
	if err := SetupPassword(authPath, strings.NewReader("admin:panelpass1"), io.Discard); err != nil {
		t.Fatal(err)
	}
	return New(Options{
		PanelAuthPath: authPath,
		PanelToken:    "tok",
		SSHTunPath:    filepath.Join(dir, "sshtun.json"),
		WarpPath:      filepath.Join(dir, "warpp.json"),
		PortalPath:    filepath.Join(dir, "portal.json"),
		RunDir:        filepath.Join(dir, "run"),
	})
}

func postPanel(t *testing.T, p *Panel, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Panel-Token", "tok")
	w := httptest.NewRecorder()
	if path == "/panel/api/proxy" {
		p.handleProxy(w, r)
	} else {
		p.handlePortal(w, r)
	}
	return w
}

// TestProxySaveRejectsPanelCreds — пара admin/пароль панели в полях SOCKS
// отклоняется, конфиг не пишется; другой пароль сохраняется нормально.
func TestProxySaveRejectsPanelCreds(t *testing.T) {
	dir := t.TempDir()
	p := panelWithAuth(t, dir)
	body := `{"config":{"ssh":{"enabled":true,"listen":"0.0.0.0:1081",
		"user":"admin","password":"panelpass1",
		"ssh":{"host":"ssh.example","port":22,"user":"up","password":"pw"}},
		"warp":{"enabled":false,"listen":"0.0.0.0:1082"}}}`

	if w := postPanel(t, p, "/panel/api/proxy", body); w.Code != http.StatusBadRequest {
		t.Fatalf("креды панели должны отклоняться: code=%d body=%s", w.Code, w.Body)
	}
	if _, err := os.Stat(p.opt.SSHTunPath); !os.IsNotExist(err) {
		t.Fatalf("конфиг записан несмотря на отказ: %v", err)
	}

	ok := strings.Replace(body, "panelpass1", "sockspass1", 1)
	if w := postPanel(t, p, "/panel/api/proxy", ok); w.Code != http.StatusOK {
		t.Fatalf("обычный пароль должен сохраняться: code=%d body=%s", w.Code, w.Body)
	}
}

// TestPortalSaveRejectsPanelCreds — то же для внешнего SOCKS портала.
func TestPortalSaveRejectsPanelCreds(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := panelWithAuth(t, dir)
	body := `{"config":{"enabled":false,"host":"a.pinggy.io","port":443,
		"key_file":"/k","via":"warp","auth_listen":"127.0.0.1:1085",
		"auth_user":"admin","auth_pass":"panelpass1",
		"forwards":[{"local":"127.0.0.1:1085"}]}}`
	if w := postPanel(t, p, "/panel/api/portal", body); w.Code != http.StatusBadRequest {
		t.Fatalf("креды панели должны отклоняться: code=%d body=%s", w.Code, w.Body)
	}
}

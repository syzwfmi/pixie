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
		RunDir:        filepath.Join(dir, "run"),
	})
}

func postPanel(t *testing.T, p *Panel, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Panel-Token", "tok")
	w := httptest.NewRecorder()
	p.handleProxy(w, r)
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

// TestPanelHTMLGuardsProxyCreds — страница не должна давать браузеру повод
// подставить пару входа панели в поля клиентов: у логина/пароля стоит
// readonly-заглушка (readonly-поля автозаполнение не трогает) и есть галочка
// «без учётки», которая очищает и блокирует оба поля.
func TestPanelHTMLGuardsProxyCreds(t *testing.T) {
	page := string(panelPage)
	for _, want := range []string{
		`data-guard="1" readonly`,
		`data-noauth="1"`,
		`data-lpignore="true"`,
		`пусто = без авторизации`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("в panel.html нет %q — автозаполнение может вернуться", want)
		}
	}
}

// TestPanelHTMLSecurityFieldsScoped — у карточки «безопасность» те же data-f,
// что у карточек прокси (user/password/enabled). Нескоупленный querySelector
// каждые 5 с писал логин панели в поле socks user (тот самый «admin»), а
// «сохранить» в безопасности читало оттуда данные прокси.
func TestPanelHTMLSecurityFieldsScoped(t *testing.T) {
	page := string(panelPage)
	if !strings.Contains(page, `#page-system [data-f=`) {
		t.Fatal("поля безопасности должны искаться внутри #page-system")
	}
	for _, bad := range []string{
		`document.querySelector('[data-f="user"]')`,
		`document.querySelector('[data-f="enabled"]')`,
	} {
		if strings.Contains(page, bad) {
			t.Fatalf("нескоупленный %s снова уведёт поле в карточку прокси", bad)
		}
	}
}

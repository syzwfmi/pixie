package panel

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pixie/internal/portal"
)

// TestPortalReplyMask — настройки портала отдаются в панель с маскированным
// паролем SOCKS и со снимком состояния демона (ссылка из run/portal.json).
func TestPortalReplyMask(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "portal.json")
	runDir := filepath.Join(dir, "run")
	os.MkdirAll(runDir, 0o755)

	os.WriteFile(cfgPath, []byte(`{"enabled":true,"host":"a.pinggy.io","port":443,
		"key_file":"/k","via":"warp","socks_user":"u","socks_pass":"secret",
		"auth_listen":"127.0.0.1:1085","auth_user":"px","auth_pass":"secret2",
		"forwards":[{"local":"127.0.0.1:1085"}],"rotate_minutes":50}`), 0o600)
	os.WriteFile(filepath.Join(runDir, "portal.json"),
		[]byte(`{"url":"https://x.a.pinggy.link","connected":true,"via":"warp"}`), 0o644)

	p := &Panel{opt: Options{PortalPath: cfgPath, RunDir: runDir}}
	reply := p.portalReply()

	cfg, ok := reply["config"].(portal.Config)
	if !ok {
		t.Fatalf("config: неожиданный тип %T", reply["config"])
	}
	if cfg.SocksPass != "••••••" {
		t.Fatalf("пароль не замаскирован: %q", cfg.SocksPass)
	}
	if cfg.AuthPass != "••••••" {
		t.Fatalf("пароль внешнего SOCKS не замаскирован: %q", cfg.AuthPass)
	}
	if !cfg.Enabled || cfg.Host != "a.pinggy.io" || len(cfg.Forwards) != 1 {
		t.Fatalf("конфиг разобран неверно: %+v", cfg)
	}
	if cfg.AuthListen != "127.0.0.1:1085" || cfg.AuthUser != "px" {
		t.Fatalf("параметры внешнего SOCKS потеряны: %+v", cfg)
	}
	st, ok := reply["state"].(map[string]any)
	if !ok || st["url"] != "https://x.a.pinggy.link" || st["connected"] != true {
		t.Fatalf("state не прочитан: %+v", reply["state"])
	}
	// файл на диске не тронут маскировкой
	disk, err := portal.Load(cfgPath)
	if err != nil || disk.SocksPass != "secret" {
		t.Fatalf("файл конфига испорчен: %v (%q)", err, disk.SocksPass)
	}
	if disk.AuthPass != "secret2" {
		t.Fatalf("пароль внешнего SOCKS испорчен: %q", disk.AuthPass)
	}
}

// TestPortalSaveAuthPass — «••••••» сохраняет пароль внешнего SOCKS, а пустое
// поле его очищает: пользователь должен уметь и менять, и убирать креды.
func TestPortalSaveAuthPass(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "portal.json")
	p := New(Options{PanelAuthPath: filepath.Join(dir, "panel-auth.json"),
		PanelToken: "test-token", PortalPath: cfgPath,
		RunDir: filepath.Join(dir, "run")})
	if err := os.MkdirAll(filepath.Join(dir, "run"), 0o755); err != nil {
		t.Fatal(err)
	}

	base := `{"config":{"enabled":false,"host":"a.pinggy.io","port":443,` +
		`"key_file":"/k","via":"warp","forwards":[{"local":"127.0.0.1:1085"}],` +
		`"rotate_minutes":50,"auth_listen":"127.0.0.1:1085","auth_user":"px",`
	// пароль подставляем ниже: маска означает «не менять»
	seed := base + `"auth_pass":"secret2"}}`
	if w := savePortalConfig(t, p, seed); w.Code != http.StatusOK {
		t.Fatalf("seed: code = %d, body = %s", w.Code, w.Body)
	}

	masked := base + `"auth_pass":"••••••"}}`
	if w := savePortalConfig(t, p, masked); w.Code != http.StatusOK {
		t.Fatalf("masked: code = %d, body = %s", w.Code, w.Body)
	}
	cfg, err := portal.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthPass != "secret2" {
		t.Fatalf("маска стёрла пароль: %q", cfg.AuthPass)
	}

	// очистка: пустой адрес и пустой пароль — авторизация выключается
	cleared := `{"config":{"enabled":false,"host":"a.pinggy.io","port":443,` +
		`"key_file":"/k","via":"warp","forwards":[{"local":"127.0.0.1:1085"}],` +
		`"rotate_minutes":50}}`
	if w := savePortalConfig(t, p, cleared); w.Code != http.StatusOK {
		t.Fatalf("cleared: code = %d, body = %s", w.Code, w.Body)
	}
	cfg, err = portal.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthListen != "" || cfg.AuthPass != "" || cfg.AuthUser != "" {
		t.Fatalf("креды не убрались: %+v", cfg)
	}

	// Выключение листенера с маской в пароле тоже должно убирать пару.
	seed2 := base + `"auth_pass":"secret2"}}`
	if w := savePortalConfig(t, p, seed2); w.Code != http.StatusOK {
		t.Fatalf("seed2: code = %d, body = %s", w.Code, w.Body)
	}
	off := `{"config":{"enabled":false,"host":"a.pinggy.io","port":443,` +
		`"key_file":"/k","via":"warp","forwards":[{"local":"127.0.0.1:1085"}],` +
		`"rotate_minutes":50,"auth_pass":"••••••"}}`
	if w := savePortalConfig(t, p, off); w.Code != http.StatusOK {
		t.Fatalf("off: code = %d, body = %s", w.Code, w.Body)
	}
	cfg, err = portal.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthListen != "" || cfg.AuthPass != "" || cfg.AuthUser != "" {
		t.Fatalf("секрет остался без листенера: %+v", cfg)
	}
}

// TestPortalSaveKeepsLinkFields — в старой форме полей link_* не было: POST
// заменяет конфиг целиком, поэтому сохранение из панели не должно выключать
// листенер ссылки. Явно присланное пустое поле — наоборот, выключает.
func TestPortalSaveKeepsLinkFields(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "portal.json")
	runDir := filepath.Join(dir, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := New(Options{PanelAuthPath: filepath.Join(dir, "panel-auth.json"),
		PanelToken: "test-token", PortalPath: cfgPath, RunDir: runDir})

	seed := `{"config":{"enabled":true,"host":"a.pinggy.io","port":443,` +
		`"key_file":"/k","forwards":[{"local":"127.0.0.1:8090"}],"rotate_minutes":50,` +
		`"link_listen":"127.0.0.1:8093","link_path":"/p/0123456789abcdef",` +
		`"link_public_base":"https://phone.tailnet.ts.net"}}`
	if w := savePortalConfig(t, p, seed); w.Code != http.StatusOK {
		t.Fatalf("seed: code = %d, body = %s", w.Code, w.Body)
	}

	// Форма без link_* (как было до задачи): значения остаются.
	old := `{"config":{"enabled":true,"host":"a.pinggy.io","port":443,` +
		`"key_file":"/k","forwards":[{"local":"127.0.0.1:8090"}],"rotate_minutes":50}}`
	if w := savePortalConfig(t, p, old); w.Code != http.StatusOK {
		t.Fatalf("old form: code = %d, body = %s", w.Code, w.Body)
	}
	cfg, err := portal.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LinkListen != "127.0.0.1:8093" || cfg.LinkPath != "/p/0123456789abcdef" ||
		cfg.LinkPublicBase != "https://phone.tailnet.ts.net" {
		t.Fatalf("поля ссылки потеряны: %+v", cfg)
	}

	// Явно пустые поля выключают листенер.
	off := `{"config":{"enabled":true,"host":"a.pinggy.io","port":443,` +
		`"key_file":"/k","forwards":[{"local":"127.0.0.1:8090"}],"rotate_minutes":50,` +
		`"link_listen":"","link_path":"","link_public_base":""}}`
	if w := savePortalConfig(t, p, off); w.Code != http.StatusOK {
		t.Fatalf("off: code = %d, body = %s", w.Code, w.Body)
	}
	cfg, err = portal.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LinkListen != "" || cfg.LinkPath != "" || cfg.LinkPublicBase != "" {
		t.Fatalf("листенер не выключился: %+v", cfg)
	}
}

// savePortalConfig — POST в /panel/api/portal от имени панели с токеном.
func savePortalConfig(t *testing.T, p *Panel, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/panel/api/portal", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Panel-Token", "test-token")
	w := httptest.NewRecorder()
	p.handlePortal(w, r)
	return w
}

// TestPortalSaveKeepsURLFile — сохранение из панели не должно терять
// url_file: в форме поля нет, а POST заменяет конфиг целиком. Иначе демон
// перестаёт писать run/portal.url и бот не узнаёт новую ссылку.
func TestPortalSaveKeepsURLFile(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "portal.json")
	runDir := filepath.Join(dir, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := New(Options{PanelAuthPath: filepath.Join(dir, "panel-auth.json"),
		PanelToken: "test-token", PortalPath: cfgPath, RunDir: runDir})

	body := `{"config":{"enabled":false,"host":"a.pinggy.io","port":443,` +
		`"key_file":"/k","via":"warp","forwards":[{"local":"127.0.0.1:8090"}],"rotate_minutes":50}}`

	// Конфига ещё нет: пустое поле заполняется обычным местом снимка.
	if w := savePortalConfig(t, p, body); w.Code != http.StatusOK {
		t.Fatalf("save: code = %d, body = %s", w.Code, w.Body)
	}
	cfg, err := portal.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(runDir, "portal.url"); cfg.URLFile != want {
		t.Fatalf("url_file = %q, want %q", cfg.URLFile, want)
	}

	// Свой путь из старого конфига сохраняется, а не переписывается.
	custom := filepath.Join(dir, "custom.url")
	cfg.URLFile = custom
	if err := portal.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	if w := savePortalConfig(t, p, body); w.Code != http.StatusOK {
		t.Fatalf("save 2: code = %d, body = %s", w.Code, w.Body)
	}
	cfg, err = portal.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.URLFile != custom {
		t.Fatalf("url_file = %q, want %q (потерян при сохранении)", cfg.URLFile, custom)
	}
}

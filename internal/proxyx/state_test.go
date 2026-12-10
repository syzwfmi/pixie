package proxyx

// state_test.go — сохранение конфига из панели: как ведут себя секреты,
// которые браузер видит только маской.

import (
	"path/filepath"
	"testing"
)

// seedCreds пишет конфиг с включённым SSH-выходом, SOCKS-паролем и отдельным
// паролем upstream-SSH (его трогать нельзя).
func seedCreds(t *testing.T, path string) Config {
	t.Helper()
	cfg := DefaultConfig()
	cfg.SSH.Enabled = true
	cfg.SSH.User = "pixie"
	cfg.SSH.Password = "socks-secret"
	cfg.SSH.SSH.Host = "ssh.example"
	cfg.SSH.SSH.User = "upstream"
	cfg.SSH.SSH.Password = "upstream-secret"
	if err := WriteConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestSaveConfigClearsCredsWhenUserEmpty — убрать user в панели значит выключить
// авторизацию: пароль, который форма показывает маской, должен исчезнуть, иначе
// «убрать креды» невозможно (пустое поле раньше означало «не менять»).
func TestSaveConfigClearsCredsWhenUserEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sshtun.json")
	cfg := seedCreds(t, path)

	next := cfg
	next.SSH.User = ""
	next.SSH.Password = maskPlaceholder // как в форме после GET
	if err := SaveConfig(path, next); err != nil {
		t.Fatal(err)
	}
	got := LoadConfig(path)
	if got.SSH.User != "" || got.SSH.Password != "" {
		t.Fatalf("креды не убрались: user=%q pass=%q", got.SSH.User, got.SSH.Password)
	}
	// upstream-пароль SSH — не SOCKS-секрет, его очистка не касается
	if got.SSH.SSH.Password != "upstream-secret" {
		t.Fatalf("пароль upstream затёрт: %q", got.SSH.SSH.Password)
	}
}

// TestSaveConfigKeepsCredsWhenUserSet — маска при заданном user сохраняет
// прежний пароль (обычное «сохранить» без правки поля).
func TestSaveConfigKeepsCredsWhenUserSet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sshtun.json")
	cfg := seedCreds(t, path)

	next := cfg
	next.SSH.Password = maskPlaceholder
	if err := SaveConfig(path, next); err != nil {
		t.Fatal(err)
	}
	got := LoadConfig(path)
	if got.SSH.User != "pixie" || got.SSH.Password != "socks-secret" {
		t.Fatalf("секрет потерян: user=%q pass=%q", got.SSH.User, got.SSH.Password)
	}
}

// TestSaveConfigUserWithoutPassword — SOCKS-user без пароля допустим: пароль
// необязателен, авторизация включается самим логином (socks.go/httpproxy.go
// смотрят только на user). Раньше validateConfig отвечал «задан user SOCKS без
// пароля», и включить вход по одному логину было нельзя.
func TestSaveConfigUserWithoutPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sshtun.json")
	next := DefaultConfig()
	next.SSH.Enabled = true
	next.SSH.SSH.Host = "ssh.example"
	next.SSH.SSH.User = "upstream"
	next.SSH.SSH.Password = "upstream-secret"
	next.SSH.User = "alice"
	next.SSH.Password = ""

	if err := SaveConfig(path, next); err != nil {
		t.Fatalf("user без пароля отклонён: %v", err)
	}
	got := LoadConfig(path)
	if got.SSH.User != "alice" || got.SSH.Password != "" {
		t.Fatalf("сохранено не то: user=%q pass set=%v", got.SSH.User, got.SSH.Password != "")
	}
}

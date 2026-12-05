package vault

// dav_test.go — WebDAV: доступ, авторизация, запись и защита от выхода за корень.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// startDAV поднимает только DAV-обработчик поверх временной папки.
func startDAV(t *testing.T, mut func(*Config)) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "Inbox.md", "# Inbox\n\nпривет\n")
	writeFile(t, dir, "Заметки/Идея.md", "# Идея\n")

	hash, err := bcrypt.GenerateFromPassword([]byte(testPass), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Listen: "127.0.0.1:0", Root: dir, User: "u",
		Hash: string(hash), Secret: "test-secret",
		DAV: &DAVConfig{Enabled: true, Listen: "127.0.0.1:0"},
	}
	if mut != nil {
		mut(&cfg)
	}
	srv, err := NewServer(cfg, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.DAVHandler()
	if h == nil {
		t.Fatal("DAVHandler вернул nil при dav.enabled")
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts, dir
}

func davDo(t *testing.T, ts *httptest.Server, method, p, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+p, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("u", testPass)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestDAVRequiresAuth(t *testing.T) {
	ts, _ := startDAV(t, nil)

	resp, err := http.Get(ts.URL + "/Inbox.md")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("без пароля: %d, ждали 401", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Basic") {
		t.Fatalf("нет WWW-Authenticate: %q", resp.Header.Get("WWW-Authenticate"))
	}

	req, _ := http.NewRequest("GET", ts.URL+"/Inbox.md", nil)
	req.SetBasicAuth("u", "неверный")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("неверный пароль: %d, ждали 401", resp2.StatusCode)
	}
}

func TestDAVLockout(t *testing.T) {
	ts, _ := startDAV(t, nil)

	var last int
	for i := 0; i < authMaxFails+1; i++ {
		req, _ := http.NewRequest("GET", ts.URL+"/Inbox.md", nil)
		req.SetBasicAuth("u", "неверный")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		last = resp.StatusCode
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("после %d промахов: %d, ждали 429", authMaxFails+1, last)
	}
}

func TestDAVReadWrite(t *testing.T) {
	ts, dir := startDAV(t, nil)

	// PROPFIND depth 1 — то, что делает Obsidian при первом коннекте.
	resp, body := davDo(t, ts, "PROPFIND", "/", `<?xml version="1.0"?>
<d:propfind xmlns:d="DAV:"><d:allprop/></d:propfind>`, map[string]string{"Depth": "1"})
	if resp.StatusCode != 207 {
		t.Fatalf("PROPFIND: %d (%s), ждали 207", resp.StatusCode, body)
	}
	if !strings.Contains(body, "Inbox.md") {
		t.Fatalf("в листинге нет Inbox.md: %s", body)
	}

	// PUT новой заметки.
	resp, body = davDo(t, ts, "PUT", "/Новая.md", "# Новая\n", nil)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT: %d (%s)", resp.StatusCode, body)
	}
	got, err := os.ReadFile(filepath.Join(dir, "Новая.md"))
	if err != nil {
		t.Fatalf("файл не создан: %v", err)
	}
	if string(got) != "# Новая\n" {
		t.Fatalf("содержимое %q", got)
	}

	// GET и MOVE.
	resp, body = davDo(t, ts, "GET", "/Новая.md", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "Новая") {
		t.Fatalf("GET: %d %q", resp.StatusCode, body)
	}
	resp, body = davDo(t, ts, "MOVE", "/Новая.md", "", map[string]string{
		"Destination": ts.URL + "/Переименованная.md",
	})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("MOVE: %d (%s)", resp.StatusCode, body)
	}
	if _, err := os.Stat(filepath.Join(dir, "Переименованная.md")); err != nil {
		t.Fatalf("после MOVE нет файла: %v", err)
	}

	// DELETE.
	resp, body = davDo(t, ts, "DELETE", "/Переименованная.md", "", nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE: %d (%s)", resp.StatusCode, body)
	}
	if _, err := os.Stat(filepath.Join(dir, "Переименованная.md")); !os.IsNotExist(err) {
		t.Fatalf("файл остался после DELETE: %v", err)
	}

	// MKCOL и вложенная заметка.
	resp, body = davDo(t, ts, "MKCOL", "/Папка", "", nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("MKCOL: %d (%s)", resp.StatusCode, body)
	}
	resp, body = davDo(t, ts, "PUT", "/Папка/Вложенная.md", "текст\n", nil)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT вложенной: %d (%s)", resp.StatusCode, body)
	}
	if _, err := os.Stat(filepath.Join(dir, "Папка", "Вложенная.md")); err != nil {
		t.Fatalf("нет вложенного файла: %v", err)
	}
}

func TestDAVPrefixAndLock(t *testing.T) {
	ts, _ := startDAV(t, nil)

	// Funnel может как срезать /dav, так и нет — работают оба варианта.
	resp, body := davDo(t, ts, "GET", "/dav/Inbox.md", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "привет") {
		t.Fatalf("GET с префиксом /dav: %d %q", resp.StatusCode, body)
	}
	resp, body = davDo(t, ts, "PROPFIND", "/dav/", "", map[string]string{"Depth": "0"})
	if resp.StatusCode != 207 {
		t.Fatalf("PROPFIND /dav/: %d (%s)", resp.StatusCode, body)
	}

	lock := `<?xml version="1.0"?>
<d:lockinfo xmlns:d="DAV:"><d:lockscope><d:exclusive/></d:lockscope>
<d:locktype><d:write/></d:locktype><d:owner>test</d:owner></d:lockinfo>`
	resp, body = davDo(t, ts, "LOCK", "/Inbox.md", lock, map[string]string{"Timeout": "Second-300"})
	if resp.StatusCode != 200 {
		t.Fatalf("LOCK: %d (%s)", resp.StatusCode, body)
	}
	token := resp.Header.Get("Lock-Token")
	if token == "" {
		t.Fatalf("LOCK без Lock-Token")
	}
	resp, body = davDo(t, ts, "UNLOCK", "/Inbox.md", "", map[string]string{"Lock-Token": token})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("UNLOCK: %d (%s)", resp.StatusCode, body)
	}
}

func TestDAVStaysInsideRoot(t *testing.T) {
	ts, dir := startDAV(t, nil)
	parent := filepath.Dir(dir)

	// Попытка выйти за корень: ../ обрезается, файл обязан остаться внутри.
	resp, _ := davDo(t, ts, "PUT", "/../убежал.md", "нет\n", nil)
	if resp.StatusCode < 300 {
		t.Logf("PUT с ../ принят (%d) — проверяю, что файл внутри root", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(parent, "убежал.md")); err == nil {
		t.Fatalf("файл создан вне корня: %s", filepath.Join(parent, "убежал.md"))
	}
	if _, err := os.Stat(filepath.Join(dir, "убежал.md")); err != nil {
		t.Fatalf("файл не попал и в корень: %v", err)
	}

	// Симлинк наружу не должен отдаваться.
	outside := filepath.Join(t.TempDir(), "секрет.md")
	if err := os.WriteFile(outside, []byte("секрет\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "ссылка.md")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("симлинки недоступны: %v", err)
	}
	resp, body := davDo(t, ts, "GET", "/ссылка.md", "", nil)
	if resp.StatusCode == 200 && strings.Contains(body, "секрет") {
		t.Fatalf("симлинк наружу отдан: %q", body)
	}
}

func TestDAVReadOnly(t *testing.T) {
	ts, _ := startDAV(t, func(c *Config) { c.ReadOnly = true })

	resp, body := davDo(t, ts, "PUT", "/Нельзя.md", "нет\n", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("PUT в read_only: %d (%s), ждали 403", resp.StatusCode, body)
	}

	// Чтение при этом работает.
	resp, body = davDo(t, ts, "GET", "/Inbox.md", "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("GET в read_only: %d (%s)", resp.StatusCode, body)
	}
}

func TestDAVDisabledByDefault(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "Inbox.md", "x\n")
	hash, err := bcrypt.GenerateFromPassword([]byte(testPass), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(Config{Listen: "127.0.0.1:0", Root: dir, User: "u", Hash: string(hash), Secret: "s"}, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if srv.DAVHandler() != nil || srv.DAVListen() != "" {
		t.Fatalf("DAV включён без конфига")
	}
}

func TestDAVListenRejectsPublicBind(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "Inbox.md", "x\n")
	hash, err := bcrypt.GenerateFromPassword([]byte(testPass), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"0.0.0.0:8091", ":8091", "8091", "127.0.0.1"} {
		_, err := NewServer(Config{
			Listen: "127.0.0.1:0", Root: dir, User: "u", Hash: string(hash), Secret: "s",
			DAV: &DAVConfig{Enabled: true, Listen: addr},
		}, "test", nil)
		if err == nil {
			t.Fatalf("адрес %q принят, а не должен", addr)
		}
	}
}

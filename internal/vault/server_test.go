package vault

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

const testPass = "правильный-пароль"

func startTestServer(t *testing.T, mut func(*Config)) (*httptest.Server, *http.Client, string) {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "Заметка.md", "# Заметка\n\nСм. [[Другая]]\n")
	writeFile(t, dir, "Другая.md", "# Другая\n\nпро нейросети\n")
	writeFile(t, dir, "Проекты/Идея.md", "# Идея\n")
	writeFile(t, dir, "Проекты/схема.png", "\x89PNG\r\n\x1a\nfake")
	writeFile(t, dir, "Проекты/злое.html", "<script>alert(1)</script>")

	hash, err := bcrypt.GenerateFromPassword([]byte(testPass), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Listen: "127.0.0.1:0", Root: dir, User: "u",
		Hash: string(hash), Secret: "test-secret", Title: "тестовый vault",
	}
	if mut != nil {
		mut(&cfg)
	}
	srv, err := NewServer(cfg, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return ts, client, dir
}

func get(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func postForm(t *testing.T, c *http.Client, u string, v url.Values) (int, string) {
	t.Helper()
	resp, err := c.PostForm(u, v)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func login(t *testing.T, ts *httptest.Server, c *http.Client) {
	t.Helper()
	code, body := postForm(t, c, ts.URL+"/login", url.Values{"user": {"u"}, "password": {testPass}})
	if code != http.StatusSeeOther {
		t.Fatalf("вход: код %d, тело:\n%s", code, body)
	}
}

func TestRequiresLogin(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)

	if code, body := get(t, c, ts.URL+"/"); code != 200 || !strings.Contains(body, "войти") {
		t.Fatalf("без входа нет формы логина: %d\n%s", code, body)
	}
	if code, body := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md")); code != 200 || strings.Contains(body, "См.") {
		t.Fatalf("без входа видно содержимое заметки: %d\n%s", code, body)
	}
	if code, _ := postForm(t, c, ts.URL+"/save", url.Values{"path": {"x.md"}, "content": {"взлом"}}); code != 401 {
		t.Fatalf("без входа сохранение: код %d, ожидался 401", code)
	}
	if code, body := get(t, c, ts.URL+"/healthz"); code != 200 || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("healthz без входа: %d\n%s", code, body)
	}
}

func TestLoginAndIndex(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)

	if code, _ := postForm(t, c, ts.URL+"/login", url.Values{"user": {"u"}, "password": {"неверный"}}); code != 401 {
		t.Fatalf("неверный пароль: код %d, ожидался 401", code)
	}
	login(t, ts, c)

	code, body := get(t, c, ts.URL+"/")
	if code != 200 {
		t.Fatalf("список: %d", code)
	}
	for _, want := range []string{"Заметка", "Другая", "Идея", "Проекты"} {
		if !strings.Contains(body, want) {
			t.Errorf("в списке нет %q", want)
		}
	}
	if _, err := c.PostForm(ts.URL+"/logout", url.Values{}); err != nil {
		t.Fatal(err)
	}
	if _, body := get(t, c, ts.URL+"/"); !strings.Contains(body, "войти") {
		t.Fatal("после выхода список всё ещё открыт")
	}
}

func TestNoteRendersWikiLinks(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	code, body := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md"))
	if code != 200 {
		t.Fatalf("заметка: %d", code)
	}
	if !strings.Contains(body, `<h1 id="заметка"`) || !strings.Contains(body, `>Заметка</h1>`) {
		t.Errorf("нет заголовка:\n%s", body)
	}
	if !strings.Contains(body, `href="/n/`+escapePath("Другая.md")+`" class="wl"`) {
		t.Errorf("wiki-ссылка не развернулась:\n%s", body)
	}
	if !strings.Contains(body, "Сюда ссылаются") == false {
		// обратные ссылки у «Заметка» отсутствуют — это нормально
	}
}

func TestSaveAndCreate(t *testing.T) {
	ts, c, dir := startTestServer(t, nil)
	login(t, ts, c)

	v := url.Values{"path": {"Проекты/Новая.md"}, "content": {"# Новая\n\nтекст с [[Идея]]\n"}}
	code, body := postForm(t, c, ts.URL+"/save", v)
	if code != http.StatusSeeOther {
		t.Fatalf("сохранение: %d\n%s", code, body)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "Проекты", "Новая.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != v.Get("content") {
		t.Fatalf("на диске %q", raw)
	}

	// Создание пустой заметки.
	code, _ = postForm(t, c, ts.URL+"/new", url.Values{"path": {"Идеи"}})
	if code != http.StatusSeeOther {
		t.Fatalf("создание: %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "Идеи.md")); err != nil {
		t.Fatalf("файл не создан: %v", err)
	}

	// Выход за пределы vault не проходит.
	if code, _ := postForm(t, c, ts.URL+"/save", url.Values{"path": {"../evil.md"}, "content": {"x"}}); code != 400 {
		t.Fatalf("обход пути: код %d, ожидался 400", code)
	}
	if code, _ := postForm(t, c, ts.URL+"/save", url.Values{"path": {"x.txt"}, "content": {"x"}}); code != 400 {
		t.Fatalf("запись не-.md: код %d, ожидался 400", code)
	}
}

func TestPreviewAndSearch(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	resp, err := c.PostForm(ts.URL+"/api/preview", url.Values{
		"path": {"Заметка.md"}, "content": {"см [[Другая]]"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ HTML string }
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.HTML, `class="wl"`) {
		t.Fatalf("предпросмотр не отрендерил ссылку: %q", out.HTML)
	}

	code, body := get(t, c, ts.URL+"/search?q="+url.QueryEscape("нейросет"))
	if code != 200 || !strings.Contains(body, "Другая") || !strings.Contains(body, "строка 3") {
		t.Fatalf("поиск: %d\n%s", code, body)
	}
}

func TestFiles(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	resp, err := c.Get(ts.URL + "/files/" + escapePath("Проекты/схема.png"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("картинка: %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/png") {
		t.Fatalf("тип картинки: %q", ct)
	}

	// html из vault не должен исполняться на нашем origin.
	resp2, err := c.Get(ts.URL + "/files/" + escapePath("Проекты/злое.html"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if ct := resp2.Header.Get("Content-Type"); strings.Contains(ct, "text/html") {
		t.Fatalf("html отдан как text/html: %q", ct)
	}
	if cd := resp2.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Fatalf("html без attachment: %q", cd)
	}
}

func TestVaultPrefix(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	code, body := get(t, c, ts.URL+"/vault/")
	if code != 200 || !strings.Contains(body, "Заметка") {
		t.Fatalf("префикс /vault: %d\n%s", code, body)
	}
	if !strings.Contains(body, `href="/vault/n/`+escapePath("Заметка.md")+`"`) {
		t.Fatalf("ссылки без префикса /vault:\n%s", body)
	}
	if code, _ := get(t, c, ts.URL+"/vault/n/"+escapePath("Заметка.md")); code != 200 {
		t.Fatalf("заметка под префиксом: %d", code)
	}
}

// TestConfiguredBaseSurvivesStripping — Funnel срезает /vault и приходит на
// «/», поэтому префикс для ссылок должен браться из конфига, а не из запроса.
// Иначе после сохранения браузер уезжает на /n/... и попадает в панель.
func TestConfiguredBaseSurvivesStripping(t *testing.T) {
	ts, c, _ := startTestServer(t, func(c *Config) { c.Base = "/vault" })
	login(t, ts, c)

	code, body := get(t, c, ts.URL+"/")
	if code != 200 {
		t.Fatalf("список: %d", code)
	}
	if !strings.Contains(body, `href="/vault/n/`+escapePath("Заметка.md")+`"`) {
		t.Fatalf("ссылки без префикса /vault:\\n%s", body[:min2(1200, len(body))])
	}
	// Форма правки тоже должна знать префикс.
	if _, body := get(t, c, ts.URL+"/e/"+escapePath("Заметка.md")); !strings.Contains(body, `action="/vault/save"`) {
		t.Fatalf("форма правки без префикса:\\n%s", body[:min2(800, len(body))])
	}
	if code, _ := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md")); code != 200 {
		t.Fatalf("заметка без префикса: %d", code)
	}
	// Ответ на сохранение должен вести наружу через /vault.
	resp, err := c.PostForm(ts.URL+"/save", url.Values{
		"path": {"Заметка.md"}, "content": {"# Заметка\n\nправка\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("сохранение: %d", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/vault/n/") {
		t.Fatalf("редирект после сохранения = %q, ожидался /vault/n/…", loc)
	}
}

func min2(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestLoginLockout(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	for i := 0; i < authMaxFails; i++ {
		postForm(t, c, ts.URL+"/login", url.Values{"user": {"u"}, "password": {"мимо"}})
	}
	code, _ := postForm(t, c, ts.URL+"/login", url.Values{"user": {"u"}, "password": {testPass}})
	if code != http.StatusTooManyRequests {
		t.Fatalf("после перебора: код %d, ожидался 429", code)
	}
}

func TestReadOnly(t *testing.T) {
	ts, c, _ := startTestServer(t, func(c *Config) { c.ReadOnly = true })
	login(t, ts, c)

	if code, _ := get(t, c, ts.URL+"/e/"+escapePath("Заметка.md")); code != 403 {
		t.Fatalf("правка в read-only: %d", code)
	}
	if code, _ := postForm(t, c, ts.URL+"/save", url.Values{"path": {"Заметка.md"}, "content": {"x"}}); code != 403 {
		t.Fatalf("сохранение в read-only: %d", code)
	}
	if code, _ := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md")); code != 200 {
		t.Fatalf("просмотр в read-only: %d", code)
	}
}

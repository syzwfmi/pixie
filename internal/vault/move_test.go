package vault

// move_test.go — Vault.Move и роут POST /api/move: перетаскивание заметок
// между папками (drag&drop в сайдбаре, на телефоне — через Pointer Events).

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveBasic(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "Заметка.md", "# Заметка\n")
	writeFile(t, dir, "Проекты/Идея.md", "# Идея\n")
	writeFile(t, dir, "Проекты/.keep", "")

	dst, err := v.Move("Заметка.md", "Проекты")
	if err != nil {
		t.Fatalf("Move: %v", err)
	}
	if dst != "Проекты/Заметка.md" {
		t.Fatalf("Move вернул %q, ожидалось %q", dst, "Проекты/Заметка.md")
	}
	if _, err := os.Stat(filepath.Join(dir, "Заметка.md")); !os.IsNotExist(err) {
		t.Fatal("файл на старом месте не исчез")
	}
	b, err := os.ReadFile(filepath.Join(dir, "Проекты", "Заметка.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "# Заметка\n" {
		t.Fatalf("содержимое переехало с искажениями: %q", b)
	}
}

func TestMoveConflictSuffix(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "Папка/Идея.md", "# первая\n")
	writeFile(t, dir, "Идея.md", "# вторая\n")

	dst, err := v.Move("Идея.md", "Папка")
	if err != nil {
		t.Fatalf("Move: %v", err)
	}
	if dst != "Папка/Идея (2).md" {
		t.Fatalf("конфликт имён: получили %q, ожидалось %q", dst, "Папка/Идея (2).md")
	}
	// Третья попытка: имя у корня снова занято — « (3)».
	writeFile(t, dir, "Идея.md", "# третья\n")
	dst, err = v.Move("Идея.md", "Папка")
	if err != nil {
		t.Fatalf("Move: %v", err)
	}
	if dst != "Папка/Идея (3).md" {
		t.Fatalf("третий конфликт: %q, ожидалось %q", dst, "Папка/Идея (3).md")
	}
}

func TestMoveRejects(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "Идея.md", "# Идея\n")
	writeFile(t, dir, "Проекты/Идея.md", "# Идея\n")
	writeFile(t, dir, "Проекты/схема.png", "png")

	// Выход за корень, несуществующая папка, корзина, не-.md, файл вместо папки.
	bad := []struct{ rel, dst string }{
		{"../x.md", ""},
		{"Проекты/../../x.md", "Проекты"},
		{"Идея.md", "НетТакойПапки"},
		{"Идея.md", ".trash"},
		{"Проекты/схема.png", "Проекты"},
		{"Идея.md", "Проекты/Идея.md"},
	}
	for _, c := range bad {
		if _, err := v.Move(c.rel, c.dst); err == nil {
			t.Errorf("Move(%q, %q) прошёл без ошибки", c.rel, c.dst)
		}
	}
	// Перенос в ту же папку — без ошибки и без переименования.
	dst, err := v.Move("Проекты/Идея.md", "Проекты")
	if err != nil || dst != "Проекты/Идея.md" {
		t.Fatalf("Move в ту же папку: %q, %v", dst, err)
	}
}

// postJSON — POST с JSON-телом (для /api/move).
func postJSON(t *testing.T, c *http.Client, u, body string) (int, string) {
	t.Helper()
	resp, err := c.Post(u, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestApiMoveServer(t *testing.T) {
	ts, c, dir := startTestServer(t, nil)
	login(t, ts, c)

	code, body := postJSON(t, c, ts.URL+"/api/move", `{"path":"Заметка.md","dir":"Проекты"}`)
	if code != http.StatusOK {
		t.Fatalf("move: код %d, тело:\n%s", code, body)
	}
	var out struct {
		Ok   bool   `json:"ok"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("не разобрать ответ %q: %v", body, err)
	}
	if !out.Ok || out.Path != "Проекты/Заметка.md" {
		t.Fatalf("ответ: ok=%v path=%q", out.Ok, out.Path)
	}
	if _, err := os.Stat(filepath.Join(dir, "Проекты", "Заметка.md")); err != nil {
		t.Fatalf("файл не переехал: %v", err)
	}

	// Плохой JSON и выход за корень — 400 с ok:false.
	code, body = postJSON(t, c, ts.URL+"/api/move", `{"path":"../зло.md","dir":""}`)
	if code != http.StatusBadRequest || strings.Contains(body, `"ok":true`) {
		t.Fatalf("выход за корень: код %d, тело %s", code, body)
	}
	code, body = postJSON(t, c, ts.URL+"/api/move", `не-json`)
	if code != http.StatusBadRequest || strings.Contains(body, `"ok":true`) {
		t.Fatalf("битый json: код %d, тело %s", code, body)
	}
}

// Ссылки в ответе /api/move должны нести префикс Base (как все остальные роуты).
func TestApiMoveWithBase(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Base = "/vault" })
	login(t, ts, c)
	code, _ := postJSON(t, c, ts.URL+"/api/move", `{"path":"Заметка.md","dir":"Проекты"}`)
	if code != http.StatusOK {
		t.Fatalf("move под префиксом: код %d", code)
	}
}

func TestApiMoveGuestForbidden(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })
	resp, err := c.PostForm(ts.URL+"/guest", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if code, _ := postJSON(t, c, ts.URL+"/api/move", `{"path":"Заметка.md","dir":"Проекты"}`); code != http.StatusForbidden {
		t.Fatalf("гость перетащил заметку: код %d", code)
	}
}

func TestApiMoveReadOnlyForbidden(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.ReadOnly = true })
	login(t, ts, c)
	if code, _ := postJSON(t, c, ts.URL+"/api/move", `{"path":"Заметка.md","dir":"Проекты"}`); code != http.StatusForbidden {
		t.Fatalf("read-only перетащил заметку: код %d", code)
	}
}

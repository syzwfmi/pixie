package vault

// api_test.go — JSON-API файлового менеджера и редактора: коды, структура
// ответов и то, что за успешным ответом действительно меняется диск.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func postAPI(t *testing.T, c *http.Client, url string, v any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(v)
	resp, err := c.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func apiServer(t *testing.T) (*httptest.Server, *http.Client, string) {
	t.Helper()
	ts, c, dir := startTestServer(t, nil)
	login(t, ts, c)
	return ts, c, dir
}

func TestAPINewUntitledAndFolders(t *testing.T) {
	ts, c, dir := apiServer(t)

	code, got := postAPI(t, c, ts.URL+"/api/new", map[string]any{"kind": "note"})
	if code != 200 || got["path"] != "Untitled.md" {
		t.Fatalf("первая Untitled: %d %v", code, got)
	}
	if st, err := os.Stat(filepath.Join(dir, "Untitled.md")); err != nil || st.Size() != 0 {
		t.Fatalf("файл не пустой: %v %v", st, err)
	}
	_, got = postAPI(t, c, ts.URL+"/api/new", map[string]any{"kind": "note"})
	if got["path"] != "Untitled 1.md" {
		t.Fatalf("вторая Untitled: %v", got)
	}
	// В папку.
	code, got = postAPI(t, c, ts.URL+"/api/new", map[string]any{"kind": "note", "dir": "Проекты"})
	if code != 200 || got["path"] != "Проекты/Untitled.md" {
		t.Fatalf("в папку: %d %v", code, got)
	}
	// Папка.
	code, got = postAPI(t, c, ts.URL+"/api/new", map[string]any{"kind": "folder"})
	if code != 200 || got["path"] != "Untitled folder" {
		t.Fatalf("папка: %d %v", code, got)
	}
	if st, err := os.Stat(filepath.Join(dir, "Untitled folder")); err != nil || !st.IsDir() {
		t.Fatalf("каталог не создан: %v", err)
	}
}

func TestAPIRenameDuplicateDelete(t *testing.T) {
	ts, c, dir := apiServer(t)

	code, got := postAPI(t, c, ts.URL+"/api/rename", map[string]any{"path": "Заметка.md", "name": "Новая"})
	if code != 200 || got["path"] != "Новая.md" {
		t.Fatalf("rename: %d %v", code, got)
	}
	if _, err := os.Stat(filepath.Join(dir, "Новая.md")); err != nil {
		t.Fatalf("файл не переименован: %v", err)
	}
	// Занятое имя.
	code, got = postAPI(t, c, ts.URL+"/api/rename", map[string]any{"path": "Новая.md", "name": "Другая"})
	if code != 409 || got["kind"] != "exists" {
		t.Fatalf("перезапись: %d %v", code, got)
	}
	if _, err := os.Stat(filepath.Join(dir, "Другая.md")); err != nil {
		t.Fatalf("чужой файл пропал: %v", err)
	}
	// Плохое имя.
	code, got = postAPI(t, c, ts.URL+"/api/rename", map[string]any{"path": "Новая.md", "name": "../x"})
	if code != 400 {
		t.Fatalf("плохое имя: %d %v", code, got)
	}

	// Дублирование.
	code, got = postAPI(t, c, ts.URL+"/api/duplicate", map[string]any{"path": "Новая.md"})
	if code != 200 || got["path"] != "Новая (2).md" {
		t.Fatalf("duplicate: %d %v", code, got)
	}

	// Непустая папка без подтверждения.
	code, got = postAPI(t, c, ts.URL+"/api/delete", map[string]any{"path": "Проекты"})
	if code != 409 || got["kind"] != "notempty" {
		t.Fatalf("непустая папка: %d %v", code, got)
	}
	if _, err := os.Stat(filepath.Join(dir, "Проекты")); err != nil {
		t.Fatal("папка пропала без подтверждения")
	}
	code, _ = postAPI(t, c, ts.URL+"/api/delete", map[string]any{"path": "Проекты", "confirm": true})
	if code != 200 {
		t.Fatalf("с подтверждением: %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "Проекты")); !os.IsNotExist(err) {
		t.Fatal("папка осталась после удаления")
	}
	if _, err := os.Stat(filepath.Join(dir, ".trash", "Проекты")); err != nil {
		t.Fatalf("нет копии в корзине: %v", err)
	}
}

func TestAPIMoveFolderGuard(t *testing.T) {
	ts, c, dir := apiServer(t)
	if err := os.MkdirAll(filepath.Join(dir, "A", "B"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, got := postAPI(t, c, ts.URL+"/api/move", map[string]any{"path": "A", "dir": "A/B"})
	if code == 200 {
		t.Fatalf("папка внутрь себя прошла: %v", got)
	}
	code, got = postAPI(t, c, ts.URL+"/api/move", map[string]any{"path": "Заметка.md", "dir": "A/B"})
	if code != 200 || got["path"] != "A/B/Заметка.md" {
		t.Fatalf("заметку не перенесло: %d %v", code, got)
	}
}

func TestAPISaveConflict(t *testing.T) {
	ts, c, dir := apiServer(t)
	code, got := getJSON(t, c, ts.URL+"/api/note?path="+escapePath("Заметка.md"))
	if code != 200 || got["ok"] != true {
		t.Fatalf("note: %d %v", code, got)
	}
	mod, _ := got["mod"].(string)
	if mod == "" {
		t.Fatalf("нет mod в ответе: %v", got)
	}

	code, got = postAPI(t, c, ts.URL+"/api/save", map[string]any{
		"path": "Заметка.md", "content": "# новое\n", "base_mod": mod,
	})
	if code != 200 || got["ok"] != true {
		t.Fatalf("save: %d %v", code, got)
	}
	// Кто-то изменил файл снаружи.
	if err := os.WriteFile(filepath.Join(dir, "Заметка.md"), []byte("# снаружи\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, got = postAPI(t, c, ts.URL+"/api/save", map[string]any{
		"path": "Заметка.md", "content": "# моё\n", "base_mod": mod,
	})
	if code != 409 || got["kind"] != "conflict" {
		t.Fatalf("конфликт: %d %v", code, got)
	}
	if !strings.Contains(got["content"].(string), "снаружи") {
		t.Fatalf("не отдали актуальную версию: %v", got["content"])
	}
	// Осознанная перезапись (base_mod=0) проходит.
	code, got = postAPI(t, c, ts.URL+"/api/save", map[string]any{
		"path": "Заметка.md", "content": "# моё\n", "base_mod": "0",
	})
	if code != 200 {
		t.Fatalf("перезапись: %d %v", code, got)
	}
}

func getJSON(t *testing.T, c *http.Client, url string) (int, map[string]any) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestAPIBlockLink(t *testing.T) {
	ts, c, dir := apiServer(t)
	writeFile(t, dir, "Блок.md", "# Заголовок\n\nпервый абзац\n\nвторой абзац\n")
	code, got := postAPI(t, c, ts.URL+"/api/blocklink", map[string]any{
		"path": "Блок.md", "start": 5, "end": 5,
	})
	if code != 200 || got["ok"] != true {
		t.Fatalf("blocklink: %d %v", code, got)
	}
	id, _ := got["id"].(string)
	if !strings.HasPrefix(id, "b") {
		t.Fatalf("id: %v", got["id"])
	}
	if url, _ := got["url"].(string); !strings.HasSuffix(url, "#^"+id) {
		t.Fatalf("url: %v", got["url"])
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "Блок.md"))
	if !strings.Contains(string(raw), "^"+id) {
		t.Fatalf("маркер не записан: %q", raw)
	}
	// Второй клик отдаёт тот же id и не дублирует маркер.
	_, got = postAPI(t, c, ts.URL+"/api/blocklink", map[string]any{"path": "Блок.md", "start": 5, "end": 5})
	if got["id"] != id {
		t.Fatalf("id поменялся: %v != %v", got["id"], id)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, "Блок.md"))
	if strings.Count(string(raw), "^"+id) != 1 {
		t.Fatalf("маркер размножился: %q", raw)
	}
}

func TestAPITreeAndQuick(t *testing.T) {
	ts, c, _ := apiServer(t)
	code, got := getJSON(t, c, ts.URL+"/api/tree")
	if code != 200 || got["ok"] != true {
		t.Fatalf("tree: %d %v", code, got)
	}
	tree, _ := got["tree"].([]any)
	if len(tree) == 0 {
		t.Fatal("дерево пустое")
	}
	code, got = getJSON(t, c, ts.URL+"/api/quick")
	if code != 200 {
		t.Fatalf("quick: %d", code)
	}
	notes, _ := got["notes"].([]any)
	if len(notes) < 3 {
		t.Fatalf("мало заметок: %d", len(notes))
	}
}

func TestAPIGuestForbidden(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })
	code, body := postForm(t, c, ts.URL+"/guest", url.Values{})
	if code != http.StatusSeeOther {
		t.Fatalf("guest: %d %s", code, body)
	}
	if code, _ := postAPI(t, c, ts.URL+"/api/new", map[string]any{"kind": "note"}); code != 403 {
		t.Fatalf("гость создал заметку: %d", code)
	}
	if code, _ := postAPI(t, c, ts.URL+"/api/delete", map[string]any{"path": "Заметка.md"}); code != 403 {
		t.Fatalf("гость удалил: %d", code)
	}
}
func TestAPIQuickIncludesAttachments(t *testing.T) {
	ts, c, _ := apiServer(t)
	code, got := getJSON(t, c, ts.URL+"/api/quick")
	if code != 200 {
		t.Fatalf("quick: %d", code)
	}
	notes, _ := got["notes"].([]any)
	if len(notes) == 0 {
		t.Fatal("нет заметок")
	}
	first, _ := notes[0].(map[string]any)
	if first["kind"] != "note" {
		t.Fatalf("у заметки нет kind=note: %v", first)
	}
	files, _ := got["files"].([]any)
	if len(files) == 0 {
		t.Fatalf("вложения не попали в подсказки: %v", got)
	}
	found := false
	for _, f := range files {
		m, _ := f.(map[string]any)
		if m["name"] == "схема.png" {
			found = true
			if m["dir"] != "Проекты" || m["kind"] != "file" {
				t.Fatalf("вложение без папки/типа: %v", m)
			}
		}
		if m["name"] == "Заметка.md" {
			t.Fatalf("заметка попала в вложения: %v", m)
		}
	}
	if !found {
		t.Fatalf("нет схемы.png среди вложений: %v", files)
	}
}

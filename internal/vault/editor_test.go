package vault

// editor_test.go — ограниченный аккаунт: может править и удалять в корзину,
// но не чистит её и не восстанавливает.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

const editorPass = "редактор-пароль"

func editorServer(t *testing.T) (*httptest.Server, *http.Client, string) {
	t.Helper()
	ts, c, dir := startTestServer(t, func(cfg *Config) {
		h, err := bcrypt.GenerateFromPassword([]byte(editorPass), bcrypt.MinCost)
		if err != nil {
			t.Fatal(err)
		}
		cfg.EditorUser = "editor"
		cfg.EditorHash = string(h)
	})
	t.Cleanup(ts.Close)
	code, body := postForm(t, c, ts.URL+"/login", url.Values{"user": {"editor"}, "password": {editorPass}})
	if code != http.StatusSeeOther {
		t.Fatalf("вход редактором: %d %s", code, body)
	}
	return ts, c, dir
}

func TestEditorCaps(t *testing.T) {
	ts, c, dir := editorServer(t)

	// Может править и создавать.
	if code, body := postForm(t, c, ts.URL+"/save", url.Values{
		"path": {"Заметка.md"}, "content": {"# правка редактора\n"},
	}); code != http.StatusSeeOther {
		t.Fatalf("сохранение: %d %s", code, body)
	}
	if code, body := postForm(t, c, ts.URL+"/api/new", url.Values{"kind": {"note"}}); code == http.StatusForbidden {
		t.Fatalf("создание: %d %s", code, body)
	}

	// Может удалять файл и непустую папку (в корзину).
	code, got := postAPI(t, c, ts.URL+"/api/delete", map[string]any{"path": "Заметка.md"})
	if code != 200 || got["ok"] != true {
		t.Fatalf("удаление файла: %d %v", code, got)
	}
	if _, err := os.Stat(filepath.Join(dir, "Заметка.md")); !os.IsNotExist(err) {
		t.Fatal("файл остался на месте")
	}
	code, got = postAPI(t, c, ts.URL+"/api/delete", map[string]any{"path": "Проекты", "confirm": true})
	if code != 200 {
		t.Fatalf("удаление папки: %d %v", code, got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".trash", "Проекты")); err != nil {
		t.Fatalf("папки нет в корзине: %v", err)
	}

	// Не может чистить корзину и восстанавливать.
	if code, _ := postForm(t, c, ts.URL+"/purge", url.Values{"path": {".trash/Проекты/Идея.md"}}); code != http.StatusForbidden {
		t.Fatalf("редактор очистил корзину: %d", code)
	}
	// Восстановить может (это отмена удаления)…
	code, body := postForm(t, c, ts.URL+"/restore", url.Values{"path": {".trash/Проекты/Идея.md"}})
	if code != http.StatusOK && code != http.StatusSeeOther {
		t.Fatalf("редактор не восстановил: %d %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(dir, "Проекты", "Идея.md")); err != nil {
		t.Fatalf("файл не вернулся из корзины: %v", err)
	}
	// …а очистить не может: файл снова в корзину, purge — 403.
	if code, _ := postForm(t, c, ts.URL+"/delete", url.Values{"path": {"Проекты/Идея.md"}}); code != http.StatusSeeOther {
		t.Fatalf("повторное удаление: %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, ".trash", "Проекты", "Идея.md")); err != nil {
		t.Fatal("файл снова не в корзине")
	}

	// Корзину видит, восстановить может, очистить — нет.
	code, html := get(t, c, ts.URL+"/trash")
	if code != http.StatusOK {
		t.Fatalf("корзина: %d", code)
	}
	if strings.Contains(html, "/purge") {
		t.Fatal("редактору нарисована кнопка очистки")
	}
	if !strings.Contains(html, "/restore") {
		t.Fatal("редактору не нарисована кнопка восстановления")
	}
	if !strings.Contains(html, "не очищать") {
		t.Fatal("нет пояснения про ограничение")
	}

	// Capabilities в API.
	code, note := getJSON(t, c, ts.URL+"/api/note?path="+escapePath("Другая.md"))
	if code != 200 {
		t.Fatalf("note: %d", code)
	}
	cap0, _ := note["capabilities"].(map[string]any)
	if cap0["write"] != true || cap0["trash"] != true || cap0["purge"] != false || cap0["restore"] != true {
		t.Fatalf("capabilities редактора: %v", cap0)
	}
}

func TestOwnerStillCanPurge(t *testing.T) {
	ts, c, dir := startTestServer(t, func(cfg *Config) {
		h, _ := bcrypt.GenerateFromPassword([]byte(editorPass), bcrypt.MinCost)
		cfg.EditorUser = "editor"
		cfg.EditorHash = string(h)
	})
	login(t, ts, c)                                            // владелец
	if code, _ := postForm(t, c, ts.URL+"/delete", url.Values{"path": {"Заметка.md"}}); code != http.StatusSeeOther {
		t.Fatalf("владелец не удалил: %d", code)
	}
	if code, _ := postForm(t, c, ts.URL+"/purge", url.Values{"path": {".trash/Заметка.md"}}); code != http.StatusSeeOther {
		t.Fatalf("владелец не очистил корзину: %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, ".trash", "Заметка.md")); !os.IsNotExist(err) {
		t.Fatal("файл остался в корзине")
	}
}
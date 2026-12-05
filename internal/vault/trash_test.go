package vault

// trash_test.go — корзина: Delete/Trash/Restore/Purge на уровне vault и
// серверные роуты /delete, /trash, /restore, /purge. Существующие тесты не
// трогаем — всё здесь.

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeleteRestorePurgeCycle(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "Проекты/Идея.md", "# Идея\n")

	// Удаление: файл уезжает в .trash с тем же относительным путём.
	if err := v.Delete("Проекты/Идея.md"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Проекты", "Идея.md")); !os.IsNotExist(err) {
		t.Fatal("файл остался на месте после Delete")
	}
	b, err := os.ReadFile(filepath.Join(dir, ".trash", "Проекты", "Идея.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "# Идея\n" {
		t.Fatalf("в корзине лежит не то: %q", b)
	}
	items, err := v.Trash()
	if err != nil {
		t.Fatalf("Trash: %v", err)
	}
	if len(items) != 1 || items[0].Path != ".trash/Проекты/Идея.md" {
		t.Fatalf("Trash: %+v", items)
	}
	// mtime — момент удаления, по нему корзина показывает «когда удалён».
	if age := time.Since(items[0].Mod); age > time.Minute {
		t.Fatalf("mtime корзины слишком старый: %v", items[0].Mod)
	}

	// Восстановление на исходное место.
	dst, err := v.Restore(".trash/Проекты/Идея.md")
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if dst != "Проекты/Идея.md" {
		t.Fatalf("Restore вернул %q", dst)
	}
	if _, err := os.Stat(filepath.Join(dir, "Проекты", "Идея.md")); err != nil {
		t.Fatalf("файл не вернулся: %v", err)
	}
	if items, _ := v.Trash(); len(items) != 0 {
		t.Fatalf("корзина не опустела: %+v", items)
	}

	// Восстановление на занятое имя — « (2)». Корзина к этому моменту пуста:
	// удаляем заметку, на её место кладём другую, возвращаем первую.
	writeFile(t, dir, "Проекты/Идея.md", "# новая\n")
	if err := v.Delete("Проекты/Идея.md"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	writeFile(t, dir, "Проекты/Идея.md", "# занято\n")
	dst, err = v.Restore(".trash/Проекты/Идея.md")
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if dst != "Проекты/Идея (2).md" {
		t.Fatalf("занятое имя: %q, ожидалось %q", dst, "Проекты/Идея (2).md")
	}
	b, err = os.ReadFile(filepath.Join(dir, "Проекты", "Идея (2).md"))
	if err != nil || string(b) != "# новая\n" {
		t.Fatalf("содержимое восстановленного: %q, %v", b, err)
	}
	if items, _ := v.Trash(); len(items) != 0 {
		t.Fatalf("корзина не опустела: %+v", items)
	}

	// Удаление навсегда.
	writeFile(t, dir, "Проекты/Идея.md", "# насовсем\n")
	if err := v.Delete("Проекты/Идея.md"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := v.Purge(".trash/Проекты/Идея.md"); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".trash", "Проекты", "Идея.md")); !os.IsNotExist(err) {
		t.Fatal("после Purge файл на месте")
	}
	if items, _ := v.Trash(); len(items) != 0 {
		t.Fatalf("корзина не опустела после Purge: %+v", items)
	}
}

// Удалённая папка «Проекты/» восстанавливается, даже если её снесли вместе
// с заметкой.
func TestRestoreRecreatesMissingDirs(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "Глубоко/Вложенно/Идея.md", "# Идея\n")
	if err := v.Delete("Глубоко/Вложенно/Идея.md"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	os.RemoveAll(filepath.Join(dir, "Глубоко"))
	dst, err := v.Restore(".trash/Глубоко/Вложенно/Идея.md")
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if dst != "Глубоко/Вложенно/Идея.md" {
		t.Fatalf("Restore вернул %q", dst)
	}
	if _, err := os.Stat(filepath.Join(dir, "Глубоко", "Вложенно", "Идея.md")); err != nil {
		t.Fatalf("файл не вернулся: %v", err)
	}
}

func TestDeleteConflictTimestampSuffix(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "Идея.md", "# первая\n")
	if err := v.Delete("Идея.md"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	writeFile(t, dir, "Идея.md", "# вторая\n")
	if err := v.Delete("Идея.md"); err != nil {
		t.Fatalf("второй Delete: %v", err)
	}
	items, err := v.Trash()
	if err != nil {
		t.Fatalf("Trash: %v", err)
	}
	var stamped []string
	for _, it := range items {
		if it.Path != ".trash/Идея.md" {
			stamped = append(stamped, it.Path)
		}
	}
	if len(stamped) != 1 {
		t.Fatalf("ожидался один файл с суффиксом, в корзине: %+v", items)
	}
	// Суффикс -YYYYMMDD-HHMMSS перед расширением: «.trash/Идея-20260102-150405.md».
	if !strings.Contains(stamped[0], "Идея-20") || !strings.HasSuffix(stamped[0], ".md") {
		t.Fatalf("суффикс времени не там: %q", stamped[0])
	}
}

func TestDeleteRejects(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "Идея.md", "# Идея\n")

	if err := v.Delete("нет.md"); err != ErrNotFound {
		t.Fatalf("Delete несуществующего: %v", err)
	}
	if err := v.Delete("../x.md"); err != ErrBadPath {
		t.Fatalf("Delete за корень: %v", err)
	}
	writeFile(t, dir, ".trash/чужое.md", "x")
	if err := v.Delete(".trash/чужое.md"); err == nil {
		t.Fatal("Delete файла из корзины прошёл")
	}
	// Purge работает только внутри корзины.
	if err := v.Purge("Идея.md"); err == nil {
		t.Fatal("Purge заметки мимо корзины прошёл")
	}
	if err := v.Purge(".trash"); err == nil {
		t.Fatal("Purge самой корзины прошёл")
	}
}

// EmptyTrash стирает всю корзину разом, не трогая заметки в vault.
func TestEmptyTrash(t *testing.T) {
	v, dir := newTestVault(t)

	// Корзины ещё нет — это пустая корзина, а не ошибка.
	if n, err := v.EmptyTrash(); err != nil || n != 0 {
		t.Fatalf("пустая корзина: n=%d err=%v", n, err)
	}

	for rel, body := range map[string]string{
		"Проекты/Идея.md":              "# Идея\n",
		"Проекты/Вложенная/Глубоко.md": "# Глубоко\n",
		"Корень.md":                    "# Корень\n",
	} {
		writeFile(t, dir, rel, body)
		if err := v.Delete(rel); err != nil {
			t.Fatalf("Delete %s: %v", rel, err)
		}
	}
	if items, _ := v.Trash(); len(items) != 3 {
		t.Fatalf("в корзине не 3 файла: %+v", items)
	}

	n, err := v.EmptyTrash()
	if err != nil {
		t.Fatalf("EmptyTrash: %v", err)
	}
	if n != 3 {
		t.Fatalf("EmptyTrash удалил %d файлов, ждали 3", n)
	}
	if items, err := v.Trash(); err != nil || len(items) != 0 {
		t.Fatalf("корзина не опустела: %+v, %v", items, err)
	}
	// Ничего не «вернулось» в vault и подпапки корзины подчищены.
	for _, rel := range []string{"Проекты/Идея.md", "Проекты/Вложенная/Глубоко.md", "Корень.md"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("%s остался в vault", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".trash", "Проекты")); !os.IsNotExist(err) {
		t.Fatal("пустая подпапка корзины осталась")
	}
}

func TestTrashServerRoutes(t *testing.T) {
	ts, c, dir := startTestServer(t, nil)
	login(t, ts, c)

	// Удаление — редирект на главную, файл в корзине.
	code, body := postForm(t, c, ts.URL+"/delete", url.Values{"path": {"Проекты/Идея.md"}})
	if code != http.StatusSeeOther {
		t.Fatalf("delete: код %d, тело:\n%s", code, body)
	}
	if _, err := os.Stat(filepath.Join(dir, ".trash", "Проекты", "Идея.md")); err != nil {
		t.Fatalf("в корзине нет файла: %v", err)
	}

	// Страница корзины показывает файл и время удаления.
	code, body = get(t, c, ts.URL+"/trash")
	if code != http.StatusOK {
		t.Fatalf("страница корзины: код %d", code)
	}
	if !strings.Contains(body, "Проекты/Идея.md") || !strings.Contains(body, "удалено") {
		t.Fatalf("на странице корзины нет файла:\n%s", body)
	}

	// Восстановление — редирект на корзину, файл вернулся.
	code, body = postForm(t, c, ts.URL+"/restore", url.Values{"path": {".trash/Проекты/Идея.md"}})
	if code != http.StatusSeeOther {
		t.Fatalf("restore: код %d, тело:\n%s", code, body)
	}
	if _, err := os.Stat(filepath.Join(dir, "Проекты", "Идея.md")); err != nil {
		t.Fatalf("файл не восстановился: %v", err)
	}

	// Удаление навсегда.
	postForm(t, c, ts.URL+"/delete", url.Values{"path": {"Проекты/Идея.md"}})
	code, body = postForm(t, c, ts.URL+"/purge", url.Values{"path": {".trash/Проекты/Идея.md"}})
	if code != http.StatusSeeOther {
		t.Fatalf("purge: код %d, тело:\n%s", code, body)
	}
	if _, err := os.Stat(filepath.Join(dir, ".trash", "Проекты", "Идея.md")); !os.IsNotExist(err) {
		t.Fatal("после purge файл на месте")
	}
}

// Кнопка «очистить корзину» и роут POST /trash/empty.
func TestEmptyTrashRoute(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	for _, rel := range []string{"Проекты/Идея.md", "Заметка.md"} {
		if code, body := postForm(t, c, ts.URL+"/delete", url.Values{"path": {rel}}); code != http.StatusSeeOther {
			t.Fatalf("delete %s: %d %s", rel, code, body)
		}
	}

	code, body := get(t, c, ts.URL+"/trash")
	if code != http.StatusOK {
		t.Fatalf("корзина: %d", code)
	}
	if !strings.Contains(body, "очистить корзину") {
		t.Fatalf("нет кнопки очистки:\n%s", body)
	}
	if !strings.Contains(body, `action="/trash/empty"`) {
		t.Fatalf("нет формы очистки:\n%s", body)
	}

	code, body = postForm(t, c, ts.URL+"/trash/empty", url.Values{})
	if code != http.StatusSeeOther {
		t.Fatalf("очистка: %d %s", code, body)
	}
	code, body = get(t, c, ts.URL+"/trash")
	if !strings.Contains(body, "Корзина пуста") {
		t.Fatalf("после очистки корзина не пуста:\n%s", body)
	}
	if strings.Contains(body, "очистить корзину") {
		t.Fatal("кнопка очистки осталась в пустой корзине")
	}
}

// Редактор видит корзину и может восстановить файл, но не очищает её.
func TestEditorCannotEmptyTrash(t *testing.T) {
	ts, c, dir := editorServer(t)

	if code, body := postForm(t, c, ts.URL+"/delete", url.Values{"path": {"Заметка.md"}}); code != http.StatusSeeOther {
		t.Fatalf("delete: %d %s", code, body)
	}
	code, body := get(t, c, ts.URL+"/trash")
	if code != http.StatusOK {
		t.Fatalf("редактор не открыл корзину: %d", code)
	}
	if strings.Contains(body, "очистить корзину") {
		t.Fatalf("редактору показали очистку корзины:\n%s", body)
	}
	if code, _ := postForm(t, c, ts.URL+"/trash/empty", url.Values{}); code != http.StatusForbidden {
		t.Fatalf("редактор очистил корзину: %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, ".trash", "Заметка.md")); err != nil {
		t.Fatalf("файл в корзине исчез: %v", err)
	}
}

func TestGuestForbiddenOnTrashRoutes(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })
	resp, err := c.PostForm(ts.URL+"/guest", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if code, _ := get(t, c, ts.URL+"/trash"); code != http.StatusForbidden {
		t.Fatalf("гость открыл корзину: %d", code)
	}
	post := func(u string) {
		if code, _ := postForm(t, c, ts.URL+u, url.Values{"path": {"Заметка.md"}}); code != http.StatusForbidden {
			t.Fatalf("гость прошёл %s: %d", u, code)
		}
	}
	post("/delete")
	post("/restore")
	post("/purge")
	post("/trash/empty")
	if code, body := postJSON(t, c, ts.URL+"/api/move", `{"path":"Заметка.md","dir":"Проекты"}`); code != http.StatusForbidden {
		t.Fatalf("гость перетащил заметку: %d, тело:\n%s", code, body)
	}
}

func TestReadOnlyForbiddenOnTrashRoutes(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.ReadOnly = true })
	login(t, ts, c)

	if code, _ := get(t, c, ts.URL+"/trash"); code != http.StatusForbidden {
		t.Fatalf("read-only открыл корзину: %d", code)
	}
	if code, _ := postForm(t, c, ts.URL+"/delete", url.Values{"path": {"Заметка.md"}}); code != http.StatusForbidden {
		t.Fatalf("read-only удалил заметку: %d", code)
	}
	if code, _ := postForm(t, c, ts.URL+"/purge", url.Values{"path": {".trash/Заметка.md"}}); code != http.StatusForbidden {
		t.Fatalf("read-only стёр заметку: %d", code)
	}
	if code, _ := postForm(t, c, ts.URL+"/trash/empty", url.Values{}); code != http.StatusForbidden {
		t.Fatalf("read-only очистил корзину: %d", code)
	}
}

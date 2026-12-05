package vault

// files_test.go — операции файлового менеджера и block-id. Здесь проверяется
// именно слой диска: HTTP-обёртки и их коды — в api_test.go.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newOpsVault(t *testing.T) *Vault {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "Заметка.md", "# Заметка\n\nтекст\n")
	writeFile(t, dir, "Проекты/Идея.md", "# Идея\n")
	writeFile(t, dir, "Проекты/вложение.png", "png")
	v, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCreateUniqueSequence(t *testing.T) {
	v := newOpsVault(t)
	var got []string
	for i := 0; i < 3; i++ {
		rel, err := v.CreateUnique("", "Untitled")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, rel)
	}
	want := []string{"Untitled.md", "Untitled 1.md", "Untitled 2.md"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("имена: %v, ждали %v", got, want)
		}
	}
	// Файлы реально пустые: пользователь сразу печатает текст.
	b, err := v.Read("Untitled.md")
	if err != nil || b != "" {
		t.Fatalf("Untitled.md: %q, %v", b, err)
	}
	// Кириллица и пробелы в папке.
	if _, err := v.CreateUnique("Проекты", "Untitled"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(v.Root, "Проекты", "Untitled.md")); err != nil {
		t.Fatalf("в папку не создалось: %v", err)
	}
}

func TestMkdirUnique(t *testing.T) {
	v := newOpsVault(t)
	a, err := v.MkdirUnique("", "Untitled folder")
	if err != nil {
		t.Fatal(err)
	}
	b, err := v.MkdirUnique("", "Untitled folder")
	if err != nil {
		t.Fatal(err)
	}
	if a != "Untitled folder" || b != "Untitled folder 1" {
		t.Fatalf("папки: %q, %q", a, b)
	}
	if _, err := v.MkdirUnique("Проекты", "Untitled folder"); err != nil {
		t.Fatal(err)
	}
}

func TestRenameRules(t *testing.T) {
	v := newOpsVault(t)

	dst, err := v.Rename("Заметка.md", "Новая")
	if err != nil || dst != "Новая.md" {
		t.Fatalf("без расширения: %q, %v", dst, err)
	}
	if dst, err = v.Rename("Новая.md", "Ещё.md"); err != nil || dst != "Ещё.md" {
		t.Fatalf("с расширением: %q, %v", dst, err)
	}
	if dst, err = v.Rename("Ещё.md", "Ещё.md"); err != nil || dst != "Ещё.md" {
		t.Fatalf("то же имя: %q, %v", dst, err)
	}
	// .md.md схлопывается в один .md, а не создаётся двойным.
	if dst, err = v.Rename("Ещё.md", "Двойное.md.md"); err != nil || dst != "Двойное.md" {
		t.Fatalf("md.md: %q, %v", dst, err)
	}
	if dst, err = v.Rename("Двойное.md", "Ещё"); err != nil || dst != "Ещё.md" {
		t.Fatalf("назад: %q, %v", dst, err)
	}
	// Занятое имя не перезаписывается.
	writeFile(t, v.Root, "Занято.md", "чужое\n")
	if _, err = v.Rename("Ещё.md", "Занято"); !errors.Is(err, ErrExists) {
		t.Fatalf("ждали ErrExists, получили %v", err)
	}
	// Недопустимые имена.
	for _, bad := range []string{"", "..", "../x", "a/b", ".hidden", "имя.", "a\x00b",
		"CON", "con.md", "lpt9", "a\u200Bb", "a\u202Eb", "\uFEFFимя", strings.Repeat("я", 101)} {
		if _, err = v.Rename("Ещё.md", bad); err == nil {
			t.Fatalf("имя %q прошло", bad)
		}
	}
	// Папки переименовываются, папка поверх файла — нет.
	if dst, err = v.Rename("Проекты", "Дела"); err != nil || dst != "Дела" {
		t.Fatalf("папка: %q, %v", dst, err)
	}
	// Папку поверх существующей папки — конфликт, не слияние.
	if _, err := v.MkdirUnique("", "Проекты"); err != nil {
		t.Fatal(err)
	}
	if _, err = v.Rename("Дела", "Проекты"); !errors.Is(err, ErrExists) {
		t.Fatalf("поверх папки: %v", err)
	}
}

func TestMovePathFolders(t *testing.T) {
	v := newOpsVault(t)
	if _, err := v.MkdirUnique("", "A"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.MkdirUnique("A", "B"); err != nil {
		t.Fatal(err)
	}
	// Папку внутрь себя и внутрь потомка перемещать нельзя.
	if _, err := v.MovePath("A", "A"); err == nil {
		t.Fatal("перемещение папки в себя прошло")
	}
	if _, err := v.MovePath("A", "A/B"); err == nil {
		t.Fatal("перемещение папки в потомка прошло")
	}
	// В существующую папку с тем же именем — конфликт, а не слияние.
	if _, err := v.MkdirUnique("Проекты", "A"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.MovePath("A", "Проекты"); !errors.Is(err, ErrExists) {
		t.Fatalf("ждали ErrExists, получили %v", err)
	}
	// В свободную папку — перенос.
	dst, err := v.MovePath("Проекты/Идея.md", "")
	if err != nil || dst != "Идея.md" {
		t.Fatalf("файл в корень: %q, %v", dst, err)
	}
}

func TestDuplicateAndTrashFolder(t *testing.T) {
	v := newOpsVault(t)
	dst, err := v.Duplicate("Заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if dst != "Заметка (2).md" {
		t.Fatalf("дубликат: %q", dst)
	}
	if b, _ := v.Read(dst); b != "# Заметка\n\nтекст\n" {
		t.Fatalf("содержимое дубликата: %q", b)
	}
	// Непустая папка требует подтверждения.
	if _, err := v.DeleteTree("Проекты", false); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("без confirm: %v", err)
	}
	trashed, err := v.DeleteTree("Проекты", true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(trashed, ".trash/Проекты") {
		t.Fatalf("в корзину: %q", trashed)
	}
	if _, err := os.Stat(filepath.Join(v.Root, "Проекты")); !os.IsNotExist(err) {
		t.Fatal("папка осталась на месте")
	}
	// Пустая папка удаляется без подтверждения.
	if _, err := v.MkdirUnique("", "Пустая"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.DeleteTree("Пустая", false); err != nil {
		t.Fatalf("пустая папка: %v", err)
	}
}

func TestWriteIfUnchangedConflict(t *testing.T) {
	v := newOpsVault(t)
	st, err := v.Stat("Заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	base := st.ModTime()
	if err := v.WriteIfUnchanged("Заметка.md", "первая", base); err != nil {
		t.Fatal(err)
	}
	// Кто-то сохранил снаружи.
	time.Sleep(20 * time.Millisecond)
	if err := v.Write("Заметка.md", "снаружи"); err != nil {
		t.Fatal(err)
	}
	if err := v.WriteIfUnchanged("Заметка.md", "поверх", base); !errors.Is(err, ErrConflict) {
		t.Fatalf("ждали ErrConflict, получили %v", err)
	}
	// Свежая версия проходит.
	st2, _ := v.Stat("Заметка.md")
	if err := v.WriteIfUnchanged("Заметка.md", "после", st2.ModTime()); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureBlockID(t *testing.T) {
	v := newOpsVault(t)
	writeFile(t, v.Root, "Блоки.md", "первый абзац\n\nвторой абзац\r\n\r\n- список\r\n")

	id, _, err := v.EnsureBlockID("Блоки.md", 5, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(id, "b") || len(id) < 5 {
		t.Fatalf("id: %q", id)
	}
	raw, _ := os.ReadFile(filepath.Join(v.Root, "Блоки.md"))
	if !strings.Contains(string(raw), "^"+id) {
		t.Fatalf("маркер не дописан: %q", raw)
	}
	// CRLF сохранён.
	if !strings.Contains(string(raw), "\r\n") {
		t.Fatal("CRLF потерян")
	}
	// Повторный вызов не плодит маркеры.
	id2, _, err := v.EnsureBlockID("Блоки.md", 5, 5)
	if err != nil || id2 != id {
		t.Fatalf("повтор: %q, %v", id2, err)
	}
	raw2, _ := os.ReadFile(filepath.Join(v.Root, "Блоки.md"))
	if strings.Count(string(raw2), "^"+id) != 1 {
		t.Fatalf("маркер размножился: %q", raw2)
	}
	// Диапазон вне файла — конфликт, а не тихая правка.
	if _, _, err := v.EnsureBlockID("Блоки.md", 90, 95); !errors.Is(err, ErrConflict) {
		t.Fatalf("ждали ErrConflict, получили %v", err)
	}
}

func TestRewriteWikiLinks(t *testing.T) {
	v := newOpsVault(t)
	writeFile(t, v.Root, "Ссылается.md", "см. [[Заметка]] и [[Заметка|подпись]], ещё [[Заметка#Раздел]]\n")
	n, err := v.RewriteWikiLinks("Заметка.md", "Новая.md")
	if err != nil || n != 1 {
		t.Fatalf("переписано: %d, %v", n, err)
	}
	b, _ := v.Read("Ссылается.md")
	if !strings.Contains(b, "[[Новая]]") || !strings.Contains(b, "[[Новая|подпись]]") ||
		!strings.Contains(b, "[[Новая#Раздел]]") {
		t.Fatalf("ссылки: %q", b)
	}
	if strings.Contains(b, "[[Заметка") {
		t.Fatalf("старое имя осталось: %q", b)
	}
}

func TestAnnotatedRenderBlocks(t *testing.T) {
	v := newOpsVault(t)
	r := NewRenderer(v, "")
	src := "# Заголовок\n\nпервый абзац\n\nвторой абзац ^abc123\n"
	html, err := r.MarkdownAnnotated(src, "Заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, `data-line="1-1"`) || !strings.Contains(html, `id="заголовок"`) {
		t.Fatalf("нет аннотаций: %s", html)
	}
	if !strings.Contains(html, `id="^abc123"`) || !strings.Contains(html, `data-block="^abc123"`) {
		t.Fatalf("нет block-id: %s", html)
	}
	if strings.Contains(html, "^abc123") && !strings.Contains(html, `id="^abc123"`) {
		t.Fatalf("маркер остался текстом: %s", html)
	}
	// Обычный рендер без аннотаций и без маркера в тексте.
	plain, err := r.Markdown(src, "Заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "data-line") || strings.Contains(plain, "abc123") {
		t.Fatalf("чистый рендер: %s", plain)
	}
}

func TestAnnotatedKeepsCallouts(t *testing.T) {
	v := newOpsVault(t)
	r := NewRenderer(v, "")
	html, err := r.MarkdownAnnotated("> [!info] Заголовок\n> текст\n", "Заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, "callout") || !strings.Contains(html, `data-line=`) {
		t.Fatalf("callout сломан аннотацией: %s", html)
	}
}

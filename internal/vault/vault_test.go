package vault

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newTestVault(t *testing.T) (*Vault, string) {
	t.Helper()
	dir := t.TempDir()
	v, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	return v, dir
}

func TestCleanRejectsEscapes(t *testing.T) {
	v, _ := newTestVault(t)
	bad := []string{
		"", "   ", ".", "..", "../x.md", "a/../../x.md", "/../etc/passwd", "a//../../b",
	}
	for _, in := range bad {
		if got, err := v.Clean(in); err == nil {
			t.Errorf("Clean(%q) = %q без ошибки, ожидался отказ", in, got)
		}
	}
	good := map[string]string{
		"a.md":             "a.md",
		"./a.md":           "a.md",
		"/a.md":            "a.md",
		"Папка/Заметка.md": "Папка/Заметка.md",
		"a\\b.md":          "a/b.md",
	}
	for in, want := range good {
		got, err := v.Clean(in)
		if err != nil {
			t.Errorf("Clean(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("Clean(%q) = %q, ожидалось %q", in, got, want)
		}
	}
}

// TestRootBehindSymlink — регрессия на iOS: /var — симлинк на /private/var.
// Root и реальный путь файла должны сравниваться в одной системе координат,
// иначе Abs() отвергает любую заметку (на устройстве это давало 500).
func TestRootBehindSymlink(t *testing.T) {
	real := t.TempDir()
	writeFile(t, real, "Заметка.md", "# тут\n")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("симлинки недоступны: " + err.Error())
	}
	v, err := New(link)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(v.Root, link) {
		t.Fatalf("корень не раскрыт: %s", v.Root)
	}
	if _, err := v.Read("Заметка.md"); err != nil {
		t.Fatalf("заметка за симлинком не читается: %v", err)
	}
	if err := v.Write("Заметка.md", "# переписано\n"); err != nil {
		t.Fatalf("запись за симлинком: %v", err)
	}
	notes, err := v.List()
	if err != nil || len(notes) != 1 {
		t.Fatalf("List за симлинком: %v, %+v", err, notes)
	}
}

func TestAbsStaysInsideRoot(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "ok.md", "x")
	full, err := v.Abs("ok.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(full, dir) {
		t.Fatalf("Abs вернул путь вне vault: %s", full)
	}
	// Симлинк наружу не должен открываться.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skip("симлинки недоступны: " + err.Error())
	}
	if _, err := v.Abs("link/secret.md"); err == nil {
		t.Fatal("Abs пропустил симлинк за пределы vault")
	}
}

func TestListWriteSearch(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "a.md", "# A")
	writeFile(t, dir, "Папка/b.md", "# B\n\nпро нейросети")
	writeFile(t, dir, "Папка/image.png", "png")
	writeFile(t, dir, ".obsidian/app.json", "{}")
	writeFile(t, dir, ".hidden.md", "секрет")

	notes, err := v.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 2 {
		t.Fatalf("List: %d заметок, ожидалось 2: %+v", len(notes), notes)
	}
	var b *Note
	for i := range notes {
		if notes[i].Title == "b" {
			b = &notes[i]
		}
	}
	if b == nil || b.Dir != "Папка" {
		t.Fatalf("папка заметки не распознана: %+v", notes)
	}

	if err := v.Write("Папка/c.md", "# C\n"); err != nil {
		t.Fatal(err)
	}
	got, err := v.Read("Папка/c.md")
	if err != nil || got != "# C\n" {
		t.Fatalf("Read = %q, %v", got, err)
	}
	if err := v.Write("Папка/c.txt", "nope"); err == nil {
		t.Fatal("Write разрешил не-.md")
	}

	hits, err := v.Search("нейросет", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Path != "Папка/b.md" || hits[0].Line != 3 {
		t.Fatalf("Search: %+v", hits)
	}
	if hits, _ := v.Search("НЕЙРОСЕТ", 10); len(hits) != 1 {
		t.Fatalf("регистронезависимый поиск сломан: %+v", hits)
	}
	if hits, _ := v.Search("", 10); hits != nil {
		t.Fatalf("пустой запрос что-то нашёл: %+v", hits)
	}
}

func TestCreateIsIdempotent(t *testing.T) {
	v, dir := newTestVault(t)
	rel, err := v.Create("Заметки/Идея")
	if err != nil {
		t.Fatal(err)
	}
	if rel != "Заметки/Идея.md" {
		t.Fatalf("Create вернул %q", rel)
	}
	src, _ := v.Read(rel)
	if !strings.HasPrefix(src, "# Идея") {
		t.Fatalf("заголовок не создан: %q", src)
	}
	// Второй раз — тот же путь, содержимое не затирается.
	if err := v.Write(rel, "# своё\n"); err != nil {
		t.Fatal(err)
	}
	rel2, err := v.Create("Заметки/Идея")
	if err != nil || rel2 != rel {
		t.Fatalf("повторный Create = %q, %v", rel2, err)
	}
	if src, _ := v.Read(rel); src != "# своё\n" {
		t.Fatalf("Create затёр существующую заметку: %q", src)
	}
	_ = dir
}

func TestResolve(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "Дом.md", "")
	writeFile(t, dir, "Проекты/Идея.md", "")
	writeFile(t, dir, "Архив/Идея.md", "")
	writeFile(t, dir, "Заметки/Другая.md", "")

	cases := []struct {
		target, from, want string
	}{
		{"Дом", "Заметки/Другая.md", "Дом.md"},
		{"Дом.md", "Заметки/Другая.md", "Дом.md"},
		{"дом", "Заметки/Другая.md", "Дом.md"},
		{"[[Дом]]", "", ""},
		{"Дом#раздел", "Заметки/Другая.md", "Дом.md"},
		{"Другая", "Заметки/Другая.md", "Заметки/Другая.md"},
		{"Идея", "Проекты/Идея.md", "Проекты/Идея.md"},
		{"Идея", "Архив/Другая.md", "Архив/Идея.md"},
		{"Нет такой", "Дом.md", ""},
	}
	for _, c := range cases {
		if got := v.Resolve(c.target, c.from); got != c.want {
			t.Errorf("Resolve(%q, %q) = %q, ожидалось %q", c.target, c.from, got, c.want)
		}
	}
}

func TestBOMStripped(t *testing.T) {
	v, dir := newTestVault(t)
	bom := "\ufeff# Заголовок\n"
	if err := os.WriteFile(filepath.Join(dir, "bom.md"), []byte(bom), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := v.Read("bom.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(src, "\ufeff") {
		t.Fatalf("BOM не срезан: %q", src[:min(6, len(src))])
	}
	if err := v.Write("bom.md", bom); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "bom.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(string(raw), "\ufeff") {
		t.Fatal("Write сохранил BOM")
	}
}

func TestBacklinks(t *testing.T) {
	v, dir := newTestVault(t)
	writeFile(t, dir, "Цель.md", "")
	writeFile(t, dir, "раз.md", "см [[Цель]]")
	writeFile(t, dir, "два.md", "см [[цель|подпись]] и всё")
	writeFile(t, dir, "три.md", "без ссылок")
	writeFile(t, dir, "четыре.md", "`[[Цель]]` в коде — всё равно ссылка")

	back, err := v.Backlinks("Цель.md")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, n := range back {
		names[n.Path] = true
	}
	if !names["раз.md"] || !names["два.md"] || !names["четыре.md"] {
		t.Fatalf("backlinks неполные: %+v", names)
	}
	if names["три.md"] || names["Цель.md"] {
		t.Fatalf("backlinks лишние: %+v", names)
	}
}

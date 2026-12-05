package vault

// task_test.go — галочки в списках задач. Сервер меняет ровно один символ в
// файле: иначе синхронизация увидела бы «изменён весь файл» и погнала бы его
// между устройствами, а Obsidian — конфликт.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskCheckboxesRendered(t *testing.T) {
	ts, c, dir := startTestServer(t, nil)
	writeFile(t, dir, "Дела.md", "# Дела\n\n- [ ] первая\n- [x] вторая\n\n1. [ ] третья\n")
	login(t, ts, c)

	_, body := get(t, c, ts.URL+"/n/"+escapePath("Дела.md"))
	for _, want := range []string{`data-task="0"`, `data-task="1"`, `data-task="2"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("нет %s в HTML", want)
		}
	}
	// Именно у чекбоксов задач не должно остаться disabled (в CSS страницы
	// слово тоже встречается, поэтому смотрим только на теги input).
	for _, tag := range strings.Split(body, "<input")[1:] {
		if i := strings.Index(tag, ">"); i > 0 {
			tag = tag[:i]
		}
		if strings.Contains(tag, "data-task") && strings.Contains(tag, "disabled") {
			t.Fatalf("чекбокс задачи остался disabled: <input%s>", tag)
		}
	}
}

func TestSetTaskKeepsRestOfFile(t *testing.T) {
	ts, c, dir := startTestServer(t, nil)
	// CRLF и BOM — как у файлов, переживших Windows.
	content := "\ufeff# Дела\r\n\r\n- [ ] первая\r\n- [x] вторая\r\n- [ ] третья\r\n"
	full := filepath.Join(dir, "Дела.md")
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	login(t, ts, c)

	if code, body := postForm(t, c, ts.URL+"/api/task", map[string][]string{"path": {"Дела.md"}, "n": {"0"}, "checked": {"1"}}); code != 200 {
		t.Fatalf("переключение: %d %s", code, body)
	}
	got, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "\ufeff# Дела\r\n\r\n- [x] первая\r\n- [x] вторая\r\n- [ ] третья\r\n" {
		t.Fatalf("файл изменён не точечно:\n%q", string(got))
	}

	// Снятие галочки у третьей задачи.
	if code, _ := postForm(t, c, ts.URL+"/api/task", map[string][]string{"path": {"Дела.md"}, "n": {"2"}, "checked": {"0"}}); code != 200 {
		t.Fatalf("снятие: %d", code)
	}
	got, _ = os.ReadFile(full)
	if !strings.Contains(string(got), "- [ ] третья") {
		t.Fatalf("третья задача: %q", string(got))
	}
}

func TestSetTaskMissing(t *testing.T) {
	ts, c, dir := startTestServer(t, nil)
	writeFile(t, dir, "Пусто.md", "# без задач\n")
	login(t, ts, c)
	if code, _ := postForm(t, c, ts.URL+"/api/task", map[string][]string{"path": {"Пусто.md"}, "n": {"0"}, "checked": {"1"}}); code != 404 {
		t.Fatalf("нет задачи, а код %d", code)
	}
	if code, _ := postForm(t, c, ts.URL+"/api/task", map[string][]string{"path": {"Нет.md"}, "n": {"0"}, "checked": {"1"}}); code != 404 {
		t.Fatalf("нет файла, а код %d", code)
	}
}

func TestVaultSetTaskNative(t *testing.T) {
	dir := t.TempDir()
	v, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "t.md", "- [ ] a\n  - [x] b\n- [ ] c\n")
	if err := v.SetTask("t.md", 1, false); err != nil {
		t.Fatal(err)
	}
	src, err := v.Read("t.md")
	if err != nil {
		t.Fatal(err)
	}
	if src != "- [ ] a\n  - [ ] b\n- [ ] c\n" {
		t.Fatalf("вложенная задача: %q", src)
	}
	if err := v.SetTask("t.md", 9, true); err == nil {
		t.Fatal("несуществующая задача не дала ошибку")
	}
}

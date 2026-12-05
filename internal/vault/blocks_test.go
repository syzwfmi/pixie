package vault

// blocks_test.go — аннотированный рендер не должен падать на блоках, которые
// отрисовываются в пустую строку (определения ссылок и сносок). Такой блок
// оставляет два маркера подряд, и раньше второй принимался за «следующий тег»:
// срез уходил назад, MarkdownAnnotated паниковал, страница заметки отдавала 500.

import (
	"regexp"
	"strings"
	"testing"
)

// anchorRe вытаскивает content-addressed якоря: «^~» + 10 hex-символов.
var anchorRe = regexp.MustCompile(`data-anchor="\^(~[0-9a-f]{10})"`)

func anchorsOf(t *testing.T, r *Renderer, src string) []string {
	t.Helper()
	html, err := r.MarkdownAnnotated(src, "Заметка.md")
	if err != nil {
		t.Fatalf("рендер: %v", err)
	}
	var out []string
	for _, m := range anchorRe.FindAllStringSubmatch(html, -1) {
		out = append(out, m[1])
	}
	return out
}

// Якорь блока без ^block-id должен зависеть от текста, а не от номера строки:
// переформатирование пробелов не меняет ссылку, другой текст — меняет.
func TestBlockAnchorIsContentAddressed(t *testing.T) {
	v := newOpsVault(t)
	r := NewRenderer(v, "")

	a := anchorsOf(t, r, "первый абзац\n\nвторой   абзац\nс переносом\n")
	if len(a) != 2 {
		t.Fatalf("якорей %d, ждали 2: %v", len(a), a)
	}
	if !strings.HasPrefix(a[0], "~") {
		t.Fatalf("якорь не начинается с ~: %q", a[0])
	}
	// Настоящий block-id Obsidian обязан начинаться с буквы/цифры, поэтому
	// «~» в начале гарантирует, что хэш с ним не совпадёт.
	if blockIDRe.MatchString(" ^" + a[0]) {
		t.Fatalf("хэш выглядит как настоящий block-id: %q", a[0])
	}

	b := anchorsOf(t, r, "первый абзац\n\nвторой абзац с переносом\n")
	if len(b) != 2 || a[1] != b[1] {
		t.Fatalf("пробелы/переносы поменяли якорь: %v != %v", a, b)
	}

	c := anchorsOf(t, r, "первый абзац\n\nсовсем другой абзац\n")
	if len(c) != 2 || c[1] == a[1] {
		t.Fatalf("другой текст дал тот же якорь: %v", c)
	}

	if again := anchorsOf(t, r, "первый абзац\n\nвторой   абзац\nс переносом\n"); again[1] != a[1] {
		t.Fatalf("повторный рендер нестабилен: %v != %v", again, a)
	}
}

// Настоящий ^block-id важнее хэша: у блока должна быть одна ссылка, и она
// обязана открываться в Obsidian. Хэш-якорь — только там, где id нет.
func TestAnnotatedHashAnchorOnlyWithoutBlockID(t *testing.T) {
	v := newOpsVault(t)
	r := NewRenderer(v, "")

	html, err := r.MarkdownAnnotated("# Заголовок ^h1abc\n\nабзац без id\n\nабзац с id ^b1xyz\n", "Заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="^h1abc"`, `data-block="^h1abc"`, `id="^b1xyz"`, `data-block="^b1xyz"`} {
		if !strings.Contains(html, want) {
			t.Errorf("нет %s: %s", want, html)
		}
	}
	if n := strings.Count(html, "data-anchor="); n != 1 {
		t.Fatalf("data-anchor %d раз, ждали 1 (только абзац без id): %s", n, html)
	}
	if !strings.Contains(html, `data-anchor="^~`) {
		t.Fatalf("у абзаца без id нет хэш-якоря: %s", html)
	}
	if strings.Contains(html, `data-block="^~`) {
		t.Fatal("хэш-якорь попал в data-block: клиент примет его за настоящий id")
	}
}

func TestAnnotatedEmptyBlocksDoNotPanic(t *testing.T) {
	v := newOpsVault(t)
	r := NewRenderer(v, "")

	cases := []string{
		"[x]: https://example.com/a\n\nтекст",          // минимум из отчёта
		"[a]: https://a\n[b]: https://b\n\nтекст",      // два определения подряд
		"абзац\n\n[x]: https://example.com/a\n\nтекст", // абзац + определение + абзац
		"[x]: https://example.com/a\n# заголовок",      // определение + заголовок
		"текст\n\n[x]: https://example.com/a",          // определение в конце
		"[x]: https://example.com/a",                   // только определение
		"[^1]: сноска\n\nтекст",                        // определение сноски
		"обычная заметка\n\nвторой абзац",              // контроль
		"", // пустой документ
	}
	for i, src := range cases {
		html, err := r.MarkdownAnnotated(src, "Заметка.md")
		if err != nil {
			t.Fatalf("случай %d: %v", i, err)
		}
		if strings.Contains(html, "<!--b:") {
			t.Errorf("случай %d: служебный маркер остался в выводе: %s", i, html)
		}
	}
}

func TestAnnotatedNonEmptyBlocksKeepLines(t *testing.T) {
	v := newOpsVault(t)
	r := NewRenderer(v, "")

	// Определение ссылки пустое и атрибута не получает, а соседние абзацы —
	// получают: без этого прыжки по оглавлению и правка по блокам ломаются.
	html, err := r.MarkdownAnnotated("[x]: https://example.com/a\n\nтекст\n", "Заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, `data-line=`) {
		t.Fatalf("нет data-line у непустого блока: %s", html)
	}
	if !strings.Contains(html, "текст") {
		t.Fatalf("потерялся текст: %s", html)
	}
}

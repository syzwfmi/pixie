package vault

import (
	"strings"
	"testing"
)

func renderFixture(t *testing.T, base string) (*Renderer, string) {
	t.Helper()
	v, dir := newTestVault(t)
	writeFile(t, dir, "Другая.md", "# Другая\n")
	writeFile(t, dir, "Проекты/Идея.md", "# Идея\n")
	writeFile(t, dir, "Проекты/схема.png", "png")
	return NewRenderer(v, base), dir
}

func TestMarkdownBasics(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("# Заголовок\n\n**жирный** и `код`\n\n- один\n- два\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<h1 id="заголовок">Заголовок</h1>`,
		"<strong>жирный</strong>",
		"<code>код</code>",
		"<li>один</li>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("нет %q в выводе:\n%s", want, out)
		}
	}
}

func TestMarkdownWikiLinks(t *testing.T) {
	r, _ := renderFixture(t, "")
	cases := []struct {
		src, from string
		want      []string
		notWant   []string
	}{
		{
			src:  "см [[Другая]]",
			from: "заметка.md",
			want: []string{
				`href="/n/` + escapePath("Другая.md") + `" class="wl"`,
				">Другая</a>",
			},
		},
		{
			src:  "см [[Другая|по-своему]]",
			from: "заметка.md",
			want: []string{">по-своему</a>"},
		},
		{
			src:  "см [[Идея]] из папки",
			from: "Проекты/заметка.md",
			want: []string{`href="/n/` + escapePath("Проекты/Идея.md") + `"`},
		},
		{
			src:     "см [[Нет такой]]",
			from:    "заметка.md",
			want:    []string{`class="wl missing"`},
			notWant: []string{"href=\"/n/"},
		},
		{
			src:  "[[Другая#Раздел про всё]]",
			from: "заметка.md",
			want: []string{"#раздел-про-всё"},
		},
		{
			src:     "```\n[[Другая]]\n```\n",
			from:    "заметка.md",
			want:    []string{"[[Другая]]"},
			notWant: []string{`class="wl"`},
		},
		{
			src:  "![[схема.png]]",
			from: "Проекты/Идея.md",
			want: []string{`<img src="/files/` + escapePath("Проекты/схема.png") + `"`},
		},
		{
			src:  "[текст](Другая.md)",
			from: "заметка.md",
			want: []string{`href="/n/` + escapePath("Другая.md") + `"`},
		},
		{
			src:  "![](схема.png)",
			from: "Проекты/Идея.md",
			want: []string{`src="/files/` + escapePath("Проекты/схема.png") + `"`},
		},
	}
	for _, c := range cases {
		out, err := r.Markdown(c.src, c.from)
		if err != nil {
			t.Fatalf("%q: %v", c.src, err)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%q: нет %q в выводе:\n%s", c.src, w, out)
			}
		}
		for _, nw := range c.notWant {
			if strings.Contains(out, nw) {
				t.Errorf("%q: лишнее %q в выводе:\n%s", c.src, nw, out)
			}
		}
	}
}

func TestMarkdownBasePrefix(t *testing.T) {
	r, _ := renderFixture(t, "/vault/")
	out, err := r.Markdown("[[Другая]] и ![](Проекты/схема.png)", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `href="/vault/n/`+escapePath("Другая.md")+`"`) {
		t.Errorf("ссылка без префикса:\n%s", out)
	}
	if !strings.Contains(out, `src="/vault/files/`+escapePath("Проекты/схема.png")+`"`) {
		t.Errorf("картинка без префикса:\n%s", out)
	}
}

func TestMarkdownDoesNotEscapeHTML(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("<script>alert(1)</script>\n\nобычный текст", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "<script>") {
		t.Fatalf("сырой HTML прошёл в вывод:\n%s", out)
	}
	if !strings.Contains(out, "обычный текст") {
		t.Fatalf("текст потерялся:\n%s", out)
	}
}

func TestHeadingIDsAreUnicode(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("# Привет, мир\n\n## Привет, мир\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `id="привет-мир"`) {
		t.Fatalf("кириллический id не сгенерирован:\n%s", out)
	}
	if !strings.Contains(out, `id="привет-мир-1"`) {
		t.Fatalf("повторный заголовок не получил уникальный id:\n%s", out)
	}
}

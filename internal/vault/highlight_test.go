package vault

import (
	"strings"
	"testing"
)

// Тесты хайлайтов ==текст== → <mark>: механизм плейсхолдеров тот же, что у
// формул, поэтому отдельно проверяем, что «==» в коде, fence и ценах не
// превращается в разметку.

func TestHighlightBasic(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("Привет ==мир== конец\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<mark>мир</mark>") {
		t.Fatalf("нет <mark> в выводе:\n%s", out)
	}
	if strings.Contains(out, "==") {
		t.Fatalf("разметка == осталась в HTML:\n%s", out)
	}
}

func TestHighlightNextToBold(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("**жирный** и ==важно== рядом\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<strong>жирный</strong>") {
		t.Fatalf("жирный потерялся:\n%s", out)
	}
	if !strings.Contains(out, "<mark>важно</mark>") {
		t.Fatalf("нет <mark> рядом с жирным:\n%s", out)
	}
}

func TestHighlightInListAndCallout(t *testing.T) {
	r, _ := renderFixture(t, "")
	src := "- пункт ==важно==\n\n> [!info] Заголовок ==с хайлайтом==\n> тело\n"
	out, err := r.Markdown(src, "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<li>пункт <mark>важно</mark></li>") {
		t.Fatalf("хайлайт в списке потерялся:\n%s", out)
	}
	if !strings.Contains(out, "Заголовок <mark>с хайлайтом</mark>") {
		t.Fatalf("хайлайт в заголовке callout потерялся:\n%s", out)
	}
}

func TestHighlightNotInCode(t *testing.T) {
	r, _ := renderFixture(t, "")
	src := "код `a ==b== c` в строке\n\n```\n==в fence==\n```\n"
	out, err := r.Markdown(src, "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<code>a ==b== c</code>") {
		t.Fatalf("inline-код изменён:\n%s", out)
	}
	if !strings.Contains(out, "==в fence==") {
		t.Fatalf("fence изменён:\n%s", out)
	}
	if strings.Contains(out, "<mark>") {
		t.Fatalf("хайлайт в коде превратился в <mark>:\n%s", out)
	}
}

func TestHighlightEdges(t *testing.T) {
	r, _ := renderFixture(t, "")
	// Одиночное «==» (сравнение), незакрытое «5==10» и пустое «====» цену и
	// текст не ломают: пары нет — разметки нет.
	out, err := r.Markdown("Сравнение a == b\n\nцена 5==10 рублей\n\nпусто ====\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "<mark>") {
		t.Fatalf("лишний <mark>:\n%s", out)
	}
	for _, want := range []string{"Сравнение a == b", "цена 5==10 рублей", "пусто ===="} {
		if !strings.Contains(out, want) {
			t.Fatalf("текст с == потерялся, нет %q:\n%s", want, out)
		}
	}
}

func TestHighlightEscapesContent(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("==a<b & c==\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	// Raw HTML в markdown не проходит, содержимое экранируется как у формул.
	if !strings.Contains(out, "<mark>a&lt;b &amp; c</mark>") {
		t.Fatalf("содержимое хайлайта не экранировано:\n%s", out)
	}
}

func TestHighlightWithMathInside(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("==формула $x$ внутри==\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `<mark>формула <span class="math">x</span> внутри</mark>`) {
		t.Fatalf("формула внутри хайлайта потерялась:\n%s", out)
	}
}

// Цветные кружки в начале хайлайта задают цвет подложки через --hl, сам
// эмодзи в HTML не попадает.
func TestHighlightEmojiColors(t *testing.T) {
	cases := []struct{ emoji, color string }{
		{"🟠", "#f2994a"}, {"🔴", "#eb5757"}, {"🟡", "#f2c94c"},
		{"🟢", "#27ae60"}, {"🔵", "#2f80ed"}, {"🟣", "#9b51e1"},
		{"🟤", "#8d6e63"}, {"⚪", "#9aa5b8"}, {"⚫", "#3a3f4a"},
	}
	for _, c := range cases {
		r, _ := renderFixture(t, "")
		out, err := r.Markdown("=="+c.emoji+" важно==\n", "заметка.md")
		if err != nil {
			t.Fatal(err)
		}
		want := `<mark style="--hl:` + c.color + `">важно</mark>`
		if !strings.Contains(out, want) {
			t.Errorf("нет %q в выводе:\n%s", want, out)
		}
		if strings.Contains(out, c.emoji) {
			t.Errorf("эмодзи %q остался в HTML:\n%s", c.emoji, out)
		}
	}
}

// Кружок с variation selector U+FE0F (как его обычно вставляет Obsidian и
// мобильные клавиатуры) срезается так же.
func TestHighlightEmojiVariationSelector(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("==\u26aa\uFE0F с vs16==\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	want := `<mark style="--hl:#9aa5b8">с vs16</mark>`
	if !strings.Contains(out, want) {
		t.Fatalf("нет %q в выводе:\n%s", want, out)
	}
}

// Кружок не в начале хайлайта — обычный текст внутри голого <mark>.
func TestHighlightEmojiNotAtStart(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("==важно 🟠==\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<mark>важно 🟠</mark>") {
		t.Fatalf("хайлайт без кружка в начале изменён:\n%s", out)
	}
}

// Хайлайт без эмодзи — прежний голый <mark>, цвет даёт CSS-дефолт var(--hl).
func TestHighlightDefaultColor(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("==просто текст==\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<mark>просто текст</mark>") {
		t.Fatalf("нет голого <mark>:\n%s", out)
	}
}

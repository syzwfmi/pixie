package vault

import (
	"strings"
	"testing"
)

// TestCalloutsRendered — цитаты с [!тип] превращаются в div.callout с иконкой
// и заголовком, обычные цитаты не трогаются.
func TestCalloutsRendered(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("> [!info] Мой заголовок\n> тело подсказки\n\n> обычная цитата", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`class="callout callout-info"`, "Мой заголовок", "тело подсказки", "обычная цитата"} {
		if !strings.Contains(out, want) {
			t.Fatalf("нет %q в выводе:\n%s", want, out)
		}
	}
	if strings.Contains(out, "[!info]") {
		t.Fatal("разметка [!info] осталась в HTML")
	}
	// Под заголовком не должно быть пустого пропуска: остаток параграфа
	// заголовка (<br> от hard-wrap, закрывающий </p>) вырезается.
	if strings.Contains(out, `</div><br>`) || strings.Contains(out, `</div></p>`) {
		t.Fatalf("пустой пропуск под заголовком callout:\n%s", out)
	}
	if !strings.Contains(out, `</span></div><p>тело подсказки`) {
		t.Fatalf("тело callout не сразу после заголовка:\n%s", out)
	}
}

// TestMathPlaceholders — формулы $…$ и $$…$$ заменяются на .math элементы с
// экранированным TeX, а $ в коде и ценах не трогается.
func TestMathPlaceholders(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("Цена $5 и $10 рядом.\n\nФормула $a + b$ в строке.\n\n$$\nc = 1\n$$\n\n`код с $x$ внутри`\n", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `class="math"`) {
		t.Fatalf("нет span.math:\n%s", out)
	}
	if strings.Contains(out, "class=\"math display\"") == false {
		t.Fatalf("нет блочной формулы:\n%s", out)
	}
	// Цена $5…$10 не должна превратиться в формулу: «Цена $5» остаётся текстом.
	if strings.Contains(out, "<span class=\"math\">5") {
		t.Fatalf("цена съехала в формулу:\n%s", out)
	}
	// Inline-код не превращается в формулы.
	if !strings.Contains(out, "<code>код с $x$ внутри</code>") {
		t.Fatalf("inline-код изменён:\n%s", out)
	}
}

// TestSearchFindsTitlesAndFiles — поиск по названию и по именам файлов-вложений.
func TestSearchFindsTitlesAndFiles(t *testing.T) {
	dir := t.TempDir()
	v, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "Уникальный заголовок.md", "# Уникальный заголовок\n")
	writeFile(t, dir, "Проекты/схема.txt", "данные\n")
	// По названию заметки.
	hits, err := v.Search("уникальный", 50)
	if err != nil || len(hits) == 0 {
		t.Fatalf("поиск по названию: hits=%v err=%v", hits, err)
	}
	if hits[0].File {
		t.Fatal("заметка помечена как файл")
	}
	// По имени файла-вложения.
	hits, err = v.Search("схема", 50)
	if err != nil || len(hits) == 0 {
		t.Fatalf("поиск файла: hits=%v err=%v", hits, err)
	}
	if !hits[0].File {
		t.Fatalf("ожидали файл-хит: %+v", hits[0])
	}
}

package vault

import (
	"strings"
	"testing"
)

// TestCalloutsKeepSurroundingText — текст между callout-цитатами не должен
// выпадать из статьи (раньше терялся всё, что стояло перед <blockquote>),
// а порядок «текст — плашка — текст» сохраняется.
func TestCalloutsKeepSurroundingText(t *testing.T) {
	r, _ := renderFixture(t, "")
	src := "> [!info] Плашка раз\n> тело раз\n\nТекст между плашками.\n\n> [!warning] Плашка два\n> тело два\n\nХвостовой текст."
	out, err := r.Markdown(src, "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	order := []string{"Плашка раз", "тело раз", "Текст между плашками.", "Плашка два", "тело два", "Хвостовой текст."}
	pos := -1
	for _, want := range order {
		p := strings.Index(out, want)
		if p < 0 {
			t.Fatalf("потерян фрагмент %q в выводе:\n%s", want, out)
		}
		if p < pos {
			t.Fatalf("нарушен порядок: %q раньше предыдущего:\n%s", want, out)
		}
		pos = p
	}
}

// TestCalloutEdgeCases — пустое тело и inline-начало не ломают разметку.
func TestCalloutEdgeCases(t *testing.T) {
	r, _ := renderFixture(t, "")
	// Пустое тело: без хвоста не должно остаться висячего <p>.
	out, err := r.Markdown("> [!note]\n\nДальше обычный текст.", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "<p></p>") || strings.Count(out, "<p>") != strings.Count(out, "</p>") {
		t.Fatalf("пустой callout даёт мусор:\n%s", out)
	}
	// Inline-начало тела (жирный текст сразу после заголовка).
	out, err = r.Markdown("> [!tip] Совет\n> **важно** прочитать", "заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "<p>") != strings.Count(out, "</p>") {
		t.Fatalf("несбалансированные <p> при inline-начале:\n%s", out)
	}
	if !strings.Contains(out, "<p><strong>важно</strong> прочитать</p>") {
		t.Fatalf("inline-тело не обёрнуто в <p>:\n%s", out)
	}
}

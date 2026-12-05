package vault

import (
	"strings"
	"testing"
)

// TestWikiSelfHeadingLink — [[#Раздел]] ссылается на заголовок этой же
// заметки: рендерится в якорь с текстом раздела, а не остаётся сырым текстом.
func TestWikiSelfHeadingLink(t *testing.T) {
	r, _ := renderFixture(t, "")
	src := "## 15. Литература и русская школа\n\nсм. [[#15. Литература и русская школа]] и [[#15. Литература и русская школа|лит-ру]]\n"
	out, err := r.Markdown(src, "Звук/00. Сводное.md")
	if err != nil {
		t.Fatal(err)
	}
	// Якорь по правилам slug; href процент-кодируется goldmark'ом — это
	// нормально, браузер декодирует фрагмент при переходе к id.
	if !strings.Contains(out, `href="#15-%D0%BB%D0%B8%D1%82%D0%B5%D1%80%D0%B0%D1%82%D1%83%D1%80%D0%B0-%D0%B8-%D1%80%D1%83%D1%81%D1%81%D0%BA%D0%B0%D1%8F-%D1%88%D0%BA%D0%BE%D0%BB%D0%B0"`) {
		t.Fatalf("нет якоря на раздел этой же заметки:\n%s", out)
	}
	// Подпись по умолчанию — имя раздела, с подписью — своя.
	if !strings.Contains(out, ">15. Литература и русская школа</a>") {
		t.Fatalf("подпись по умолчанию не имя раздела:\n%s", out)
	}
	if !strings.Contains(out, ">лит-ру</a>") {
		t.Fatalf("своя подпись потеряна:\n%s", out)
	}
	// Сырой вики-текст не должен остаться.
	if strings.Contains(out, "[[#") {
		t.Fatalf("сырая ссылка [[#…]] осталась:\n%s", out)
	}
}

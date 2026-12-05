package vault

import (
	"strings"
	"testing"
)

// Тесты размеров картинок: Obsidian-синтаксис ![[img|300]] / ![[img|300x200]]
// и markdown-форма ![alt|300](…) — размер попадает в width/height, alt
// чистится; не-числовой второй сегмент остаётся подписью.

func TestImgSizeWikiWidth(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("![[схема.png|300]]", "Проекты/Идея.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `width="300"`) {
		t.Fatalf("нет width=\"300\":\n%s", out)
	}
	if strings.Contains(out, `alt="|`) {
		t.Fatalf("размер остался в alt:\n%s", out)
	}
	if !strings.Contains(out, `src="/files/`+escapePath("Проекты/схема.png")+`"`) {
		t.Fatalf("нет ожидаемого src:\n%s", out)
	}
}

func TestImgSizeWikiWidthHeight(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("![[схема.png|300x200]]", "Проекты/Идея.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `width="300" height="200"`) {
		t.Fatalf("нет width/height:\n%s", out)
	}
	if strings.Contains(out, `alt="|`) {
		t.Fatalf("размер остался в alt:\n%s", out)
	}
}

func TestImgSizeCaptionKept(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("![[схема.png|Моя подпись]]", "Проекты/Идея.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `alt="Моя подпись"`) {
		t.Fatalf("подпись потерялась:\n%s", out)
	}
	if strings.Contains(out, "width=") {
		t.Fatalf("подпись съехала в размер:\n%s", out)
	}
}

func TestImgSizeMarkdownForm(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("![альт|300x200](vaultfile:Проекты/схема.png)", "Проекты/Идея.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `width="300" height="200"`) {
		t.Fatalf("нет width/height:\n%s", out)
	}
	if !strings.Contains(out, `alt="альт"`) {
		t.Fatalf("alt не почищен:\n%s", out)
	}
	if !strings.Contains(out, `src="/files/`+escapePath("Проекты/схема.png")+`"`) {
		t.Fatalf("нет ожидаемого src:\n%s", out)
	}
}

func TestImgSizeMarkdownRelative(t *testing.T) {
	r, _ := renderFixture(t, "")
	out, err := r.Markdown("![альт|300](Проекты/схема.png)", "Проекты/Идея.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `width="300"`) {
		t.Fatalf("нет width=\"300\":\n%s", out)
	}
	if !strings.Contains(out, `alt="альт"`) {
		t.Fatalf("alt не почищен:\n%s", out)
	}
	// Только ширина: height появляться не должно.
	if strings.Contains(out, `height=`) {
		t.Fatalf("лишний height:\n%s", out)
	}
}

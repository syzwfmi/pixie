package vault

// attach_test.go — ссылки на вложения из заметки. Раньше [[мануал.pdf]]
// показывался как «заметка не найдена», а [мануал](мануал.pdf) уводил на
// /n/… и отдавал 404: pdf из заметки открыть было нельзя.

import (
	"strings"
	"testing"
)

func attachFixture(t *testing.T) (*Renderer, string) {
	t.Helper()
	v, dir := newTestVault(t)
	writeFile(t, dir, "Звук/мануал.pdf", "%PDF-1.4\n")
	writeFile(t, dir, "Звук/заметка.md", "# Заметка\n")
	writeFile(t, dir, "Звук/рядом.md", "# Рядом\n")
	return NewRenderer(v, ""), dir
}

func TestWikiLinkToAttachment(t *testing.T) {
	r, _ := attachFixture(t)
	out, err := r.Markdown("См. [[мануал.pdf]] и [[Звук/мануал.pdf|мануал]].\n", "Звук/заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "wl missing") {
		t.Fatalf("существующий pdf считается пропавшей заметкой:\n%s", out)
	}
	if n := strings.Count(out, "/files/"); n != 2 {
		t.Fatalf("ждали две ссылки на /files/, получили %d:\n%s", n, out)
	}
	if !strings.Contains(out, "%D0%BC%D0%B0%D0%BD%D1%83%D0%B0%D0%BB.pdf") {
		t.Fatalf("имя файла не экранировано в href:\n%s", out)
	}
	// Подпись работает как у обычных wiki-ссылок.
	if !strings.Contains(out, ">мануал</a>") {
		t.Fatalf("подпись ссылки потерялась:\n%s", out)
	}
}

func TestWikiLinkMissingAttachmentStaysMissing(t *testing.T) {
	r, _ := attachFixture(t)
	out, err := r.Markdown("[[нет-такого.pdf]]\n", "Звук/заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "wl missing") {
		t.Fatalf("несуществующий файл должен остаться «не найдено»:\n%s", out)
	}
	if strings.Contains(out, "/files/") {
		t.Fatalf("для несуществующего файла ссылка на /files/ не нужна:\n%s", out)
	}
}

func TestRelativeAttachmentLinkRewritten(t *testing.T) {
	r, _ := attachFixture(t)
	out, err := r.Markdown("[мануал](мануал.pdf) и [папка](мануал.pdf#page=2)\n", "Звук/заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out, `href="/files/`); n != 2 {
		t.Fatalf("относительные ссылки на pdf не переписаны в /files/ (%d):\n%s", n, out)
	}
	// Якорь сохраняется: pdf.js и модалка могут его использовать.
	if !strings.Contains(out, `#page=2`) {
		t.Fatalf("фрагмент ссылки потерялся:\n%s", out)
	}
}

func TestRelativeNoteLinkStillGoesToNote(t *testing.T) {
	r, _ := attachFixture(t)
	out, err := r.Markdown("[рядом](рядом.md)\n", "Звук/заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `href="/n/`) || strings.Contains(out, "/files/") {
		t.Fatalf("ссылка на заметку должна вести в /n/:\n%s", out)
	}
}

func TestExternalAttachmentLinkUntouched(t *testing.T) {
	r, _ := attachFixture(t)
	in := "[внешний](https://example.com/a.pdf)"
	out, err := r.Markdown(in+"\n", "Звук/заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `href="https://example.com/a.pdf"`) {
		t.Fatalf("внешняя ссылка переписана:\n%s", out)
	}
	if strings.Contains(out, "/files/") {
		t.Fatalf("внешняя ссылка не должна становиться локальной:\n%s", out)
	}
}

func TestRelativeLinkToMissingFileStays(t *testing.T) {
	r, _ := attachFixture(t)
	out, err := r.Markdown("[нет](нет.pdf)\n", "Звук/заметка.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "/files/") {
		t.Fatalf("несуществующий файл не должен получать /files/:\n%s", out)
	}
}

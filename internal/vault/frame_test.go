package vault

// frame_test.go — pdf и картинки открываются в iframe модалки с того же
// origin. Общий middleware ставит DENY, и браузер показывал пустую рамку; тут
// проверяем, что файлы это разрешение перекрывают, а html-страницы — нет.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFileFraming(t *testing.T) {
	ts, c, dir := startTestServer(t, nil)
	login(t, ts, c)

	if err := os.WriteFile(filepath.Join(dir, "doc.pdf"), []byte("%PDF-1.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(ts.URL + "/files/doc.pdf")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("pdf: %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/pdf" {
		t.Fatalf("тип pdf: %q", got)
	}
	if got := resp.Header.Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Fatalf("pdf нельзя встроить в модалку: X-Frame-Options=%q", got)
	}

	// Страницы заметок по-прежнему не должны встраиваться чужими сайтами.
	page, err := c.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer page.Body.Close()
	if got := page.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("страница потеряла защиту от фреймов: %q", got)
	}
}

package vault

// upload_test.go — приём вложений и сохранение YAML frontmatter.

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func upload(t *testing.T, c *http.Client, url, notePath, filename string, data []byte) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("path", notePath)
	fw, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	w.Close()
	req, err := http.NewRequest(http.MethodPost, url+"/api/upload", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	return resp.StatusCode, out
}

func TestAPIUploadNextToNote(t *testing.T) {
	ts, c, dir := apiServer(t)
	writeFile(t, dir, "Проекты/Идея.md", "# Идея\n")

	// Картинка рядом с заметкой: в ответе — wiki-вставка.
	code, got := upload(t, c, ts.URL, "Проекты/Идея.md", "диаграмма.png", []byte("\x89PNG\r\n\x1a\nfake"))
	if code != 200 || got["ok"] != true {
		t.Fatalf("png: %d %v", code, got)
	}
	if got["path"] != "Проекты/диаграмма.png" {
		t.Fatalf("путь: %v", got["path"])
	}
	if got["md"] != "![[диаграмма.png]]" {
		t.Fatalf("markdown: %v", got["md"])
	}
	if _, err := os.Stat(filepath.Join(dir, "Проекты", "диаграмма.png")); err != nil {
		t.Fatalf("файла нет: %v", err)
	}

	// Повторная загрузка с тем же именем не затирает первую.
	_, got = upload(t, c, ts.URL, "Проекты/Идея.md", "диаграмма.png", []byte("second"))
	if got["path"] == "Проекты/диаграмма.png" {
		t.Fatalf("перезаписал: %v", got["path"])
	}

	// Не-картинка становится обычной ссылкой.
	_, got = upload(t, c, ts.URL, "Проекты/Идея.md", "данные.csv", []byte("a,b\n"))
	if !strings.HasPrefix(got["md"].(string), "[данные.csv](") {
		t.Fatalf("markdown для csv: %v", got["md"])
	}

	// Опасное имя не выводит за пределы vault.
	code, got = upload(t, c, ts.URL, "Проекты/Идея.md", "../../evil.sh", []byte("x"))
	if code != 200 {
		t.Fatalf("злое имя: %d %v", code, got)
	}
	if strings.Contains(got["path"].(string), "..") {
		t.Fatalf("путь наружу: %v", got["path"])
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil.sh")); err == nil {
		t.Fatal("файл вылез за пределы vault")
	}
}

func TestAPIUploadForbidden(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })
	if code, _ := postForm(t, c, ts.URL+"/guest", url.Values{}); code != http.StatusSeeOther {
		t.Fatal("гостевой вход не сработал")
	}
	if code, got := upload(t, c, ts.URL, "Заметка.md", "x.png", []byte("x")); code != 403 {
		t.Fatalf("гость загрузил: %d %v", code, got)
	}
}

func TestFrontmatterSurvivesSave(t *testing.T) {
	ts, c, dir := apiServer(t)
	src := "---\ntitle: Моя заметка\ntags: [a, b]\nнеизвестное_поле: 42\n---\n\n# Тело\n\nтекст\n"
	writeFile(t, dir, "FM.md", src)

	code, got := getJSON(t, c, ts.URL+"/api/note?path=FM.md")
	if code != 200 {
		t.Fatalf("note: %d", code)
	}
	if got["content"].(string) != src {
		t.Fatalf("содержимое изменилось при чтении: %q", got["content"])
	}
	mod, _ := got["mod"].(string)
	updated := strings.Replace(src, "текст", "правка", 1)
	if code, resp := postAPI(t, c, ts.URL+"/api/save", map[string]any{
		"path": "FM.md", "content": updated, "base_mod": mod,
	}); code != 200 {
		t.Fatalf("save: %d %v", code, resp)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "FM.md"))
	if string(b) != updated {
		t.Fatalf("frontmatter не сохранён целиком:\n%q", string(b))
	}
	for _, want := range []string{"title: Моя заметка", "tags: [a, b]", "неизвестное_поле: 42"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("пропало поле %q", want)
		}
	}
}
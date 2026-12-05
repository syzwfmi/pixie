package vault

// links_test.go — исходящие ссылки заметки и их отдача в /api/note и /n/.

import (

	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutgoingLinks(t *testing.T) {
	v := newOpsVault(t)
	writeFile(t, v.Root, "Связи.md", strings.Join([]string{
		"# Связи",
		"",
		"См. [[Идея]] и [[Проекты/Идея|подпись]].",
		"Ещё [[Идея#Раздел]] — дубль, не должен повториться.",
		"Картинка ![[вложение.png]].",
		"Несуществующая [[Нет такой]].",
		"Себе [[Связи]].",
		"",
	}, "\n"))

	links, err := v.Outgoing("Связи.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 3 {
		t.Fatalf("ждали 3 исходящие ссылки (Идея, вложение.png, Нет такой), получили %d: %+v", len(links), links)
	}
	byPath := map[string]OutLink{}
	for _, l := range links {
		byPath[l.Path] = l
	}
	idea, ok := byPath["Проекты/Идея.md"]
	if !ok {
		t.Fatalf("нет ссылки на Идею: %+v", links)
	}
	if idea.Title != "Идея" || idea.Missing || idea.Embed {
		t.Fatalf("ссылка на Идею: %+v", idea)
	}
	var embed *OutLink
	var missing *OutLink
	for i := range links {
		if links[i].Path == "Проекты/вложение.png" {
			embed = &links[i]
		}
		if links[i].Missing {
			missing = &links[i]
		}
	}
	if embed == nil || !embed.Embed {
		t.Fatalf("вложение не отмечено как embed: %+v", links)
	}
	if missing == nil || missing.Title != "Нет такой" || missing.Path != "" {
		t.Fatalf("несуществующая ссылка: %+v", links)
	}
	// Себе — не исходящая.
	for _, l := range links {
		if l.Path == "Связи.md" {
			t.Fatal("ссылка на себя попала в исходящие")
		}
	}
}

func TestAPINoteHasOutgoing(t *testing.T) {
	ts, c, dir := apiServer(t)
	writeFile(t, dir, "Ссылки.md", "# Ссылки\n\n[[Заметка]] и [[Нет такой]]\n")
	code, got := getJSON(t, c, ts.URL+"/api/note?path="+escapePath("Ссылки.md"))
	if code != 200 {
		t.Fatalf("note: %d", code)
	}
	out, _ := got["outgoing"].([]any)
	if len(out) != 2 {
		t.Fatalf("исходящие в API: %v", got["outgoing"])
	}
	first, _ := out[0].(map[string]any)
	if first["title"] != "Заметка" || first["path"] != "Заметка.md" {
		t.Fatalf("первая ссылка: %v", first)
	}
	if first["url"] == nil || !strings.Contains(first["url"].(string), "/n/") {
		t.Fatalf("нет url: %v", first)
	}
	second, _ := out[1].(map[string]any)
	if second["missing"] != true {
		t.Fatalf("битая ссылка не отмечена: %v", second)
	}
	// И то же самое на серверной странице заметки.
	_, body := get(t, c, ts.URL+"/n/"+escapePath("Ссылки.md"))
	if !strings.Contains(body, "Исходящие ссылки") || !strings.Contains(body, "lk-missing") {
		t.Fatalf("на странице нет карточки исходящих ссылок")
	}
	_ = os.Stat // держим импорт на случай расширения теста
	_ = filepath.Join
}
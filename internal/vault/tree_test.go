package vault

// tree_test.go — дерево сайдбара: порядок, вложенность, ссылки, подсветка.

import (
	"net/http"
	"strings"
	"testing"
)

func TestBuildTree(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "Альбом.md", "# Альбом\n")
	writeFile(t, dir, "Заметка.md", "# Заметка\n")
	writeFile(t, dir, "Проекты/Идея.md", "# Идея\n")
	writeFile(t, dir, "Проекты/Вложенная/Глубоко.md", "# Глубоко\n")
	writeFile(t, dir, "Проекты/Ящик/внутри.md", "# Внутри\n")
	writeFile(t, dir, "Проекты/схема.png", "\x89PNG\r\n\x1a\nfake")
	writeFile(t, dir, ".obsidian/app.json", "{}")
	writeFile(t, dir, ".trash/старое.md", "x\n")

	nodes, err := buildTree(dir, "/vault", "Проекты/Вложенная/Глубоко.md")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(nodes))
	for _, n := range nodes {
		names = append(names, n.Name)
	}
	// .obsidian и .trash скрыты; папка «Проекты» — первой, хотя «Альбом»
	// по алфавиту раньше: папки всегда идут перед файлами.
	if strings.Join(names, ",") != "Проекты,Альбом,Заметка" {
		t.Fatalf("верхний уровень: %v", names)
	}
	if !nodes[0].Dir {
		t.Fatalf("первым должен быть каталог, а не %q", nodes[0].Name)
	}

	var proj *treeNode
	for _, n := range nodes {
		if n.Dir && n.Name == "Проекты" {
			proj = n
		}
	}
	if proj == nil || !proj.Dir {
		t.Fatal("нет папки «Проекты»")
	}
	if proj.Files != 4 {
		t.Fatalf("в «Проекты» %d файлов, ждали 4", proj.Files)
	}
	// Внутри: сначала папки по алфавиту, потом файлы по алфавиту; у .md
	// расширение срезано.
	var got []string
	for _, n := range proj.Kids {
		got = append(got, n.Name)
	}
	if strings.Join(got, ",") != "Вложенная,Ящик,Идея,схема.png" {
		t.Fatalf("дети «Проекты»: %v", got)
	}
	byName := map[string]*treeNode{}
	for _, n := range proj.Kids {
		byName[n.Name] = n
	}
	if url := byName["Идея"].URL; url != "/vault/n/"+escapePath("Проекты/Идея.md") {
		t.Fatalf("ссылка заметки: %q", url)
	}
	if url := byName["схема.png"].URL; url != "/vault/files/"+escapePath("Проекты/схема.png") {
		t.Fatalf("ссылка вложения: %q", url)
	}

	// Активная заметка помечена, папки на пути к ней раскрыты.
	if !markTree(nodes, "Проекты/Вложенная/Глубоко.md") {
		t.Fatal("активная заметка не найдена")
	}
	if !proj.Open {
		t.Fatal("папка с активной заметкой не раскрыта")
	}
	deep := proj.Kids[0]
	if !deep.Open || !deep.Kids[0].Active {
		t.Fatalf("глубокая ветка не отмечена: open=%v active=%v", deep.Open, deep.Kids[0].Active)
	}
}

func TestSidebarRendered(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	code, body := get(t, c, ts.URL+"/n/"+escapePath("Проекты/Идея.md"))
	if code != 200 {
		t.Fatalf("заметка: %d", code)
	}
	for _, want := range []string{
		`class="sidebar"`, `<ul class="tree">`, `class="folder open"`,
		`class="row active"`, `id="navbtn"`, `id="q"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("в дереве нет %q", want)
		}
	}
	// Активная ссылка должна вести именно на открытую заметку.
	want := `href="` + "/n/" + escapePath("Проекты/Идея.md") + `" data-p="Проекты/Идея.md"`
	if !strings.Contains(body, want) {
		t.Errorf("нет активной ссылки на заметку: %q", want)
	}

	// Форма входа — без сайдбара.
	if _, body := get(t, http.DefaultClient, ts.URL+"/"); strings.Contains(body, `class="sidebar"`) {
		t.Fatal("сайдбар виден до входа")
	}
}

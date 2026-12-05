package vault

// tree.go — дерево каталогов для сайдбара (как в Obsidian: папки
// раскрываются, заметка подсвечивается, имя файла без .md).
//
// Дерево строится из файловой системы, а не из списка заметок: в vault лежат
// ещё и вложения (pdf, картинки, звук), и Obsidian показывает их рядом с
// заметками. Служебные папки (.obsidian, .trash) отфильтрованы тем же
// skipDir, что и в индексе.

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// treeNode — узел дерева: папка (Dir) или файл.
type treeNode struct {
	Name   string // как показывать: папка целиком, файл без .md
	Path   string // путь от корня vault, через /
	Dir    bool
	URL    string // ссылка (для папки пустая)
	Files  int    // сколько файлов внутри (для папки)
	Active bool   // это открытая сейчас заметка
	Open   bool   // папку надо раскрыть (в ней лежит открытая заметка)
	Kids   []*treeNode
}

// buildTree обходит vault и возвращает детей корня. base — префикс ссылок
// (/vault или пусто), active — путь открытой заметки.
func buildTree(root, base, active string) ([]*treeNode, error) {
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return nil, err
	}
	kids, _ := readTree(root, "", base, active)
	return kids, nil
}

func readTree(root, rel, base, active string) ([]*treeNode, int) {
	dir := filepath.Join(root, filepath.FromSlash(rel))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0
	}
	out := make([]*treeNode, 0, len(ents))
	total := 0
	for _, e := range ents {
		name := e.Name()
		if skipDir(name) {
			continue
		}
		childRel := name
		if rel != "" {
			childRel = rel + "/" + name
		}
		if e.IsDir() {
			kids, n := readTree(root, childRel, base, active)
			if n == 0 && len(kids) == 0 {
				// Пустую папку всё равно показываем: её могли только что
				// создать, и она должна быть видна.
				out = append(out, &treeNode{Name: name, Path: childRel, Dir: true})
				continue
			}
			out = append(out, &treeNode{Name: name, Path: childRel, Dir: true, Files: n, Kids: kids})
			total += n
			continue
		}
		if !e.Type().IsRegular() {
			// Симлинки и устройства в дерево не тянем: они уводят за корень.
			if e.Type()&os.ModeSymlink == 0 {
				continue
			}
			if st, err := os.Stat(filepath.Join(dir, name)); err != nil || !st.Mode().IsRegular() {
				continue
			}
		}
		n := &treeNode{Name: name, Path: childRel}
		if strings.EqualFold(path.Ext(name), ".md") {
			n.Name = strings.TrimSuffix(name, path.Ext(name))
			n.URL = base + "/n/" + escapePath(childRel)
			n.Active = childRel == active
		} else {
			n.URL = base + "/files/" + escapePath(childRel)
		}
		out = append(out, n)
		total++
	}
	// Папки — всегда сверху, дальше файлы; внутри группы по алфавиту без
	// учёта регистра. Папка не должна теряться между заметками: так дерево
	// читается сверху вниз и совпадает с файловым менеджером Obsidian.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a == b {
			return out[i].Name < out[j].Name
		}
		return a < b
	})
	return out, total
}

// markTree помечает активную заметку и раскрывает все папки на пути к ней:
// иначе на телефоне открытая заметка окажется в свёрнутой ветке.
func markTree(nodes []*treeNode, active string) bool {
	for _, n := range nodes {
		if n.Dir {
			if markTree(n.Kids, active) {
				n.Open = true
				return true
			}
			continue
		}
		if n.Path == active {
			n.Active = true
			return true
		}
	}
	return false
}

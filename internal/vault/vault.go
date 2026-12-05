// Package vault — веб-интерфейс к папке заметок в стиле Obsidian.
//
// Слой не знает ничего про HTTP: он умеет перечислять заметки, читать и
// писать markdown, искать по тексту и резолвить wiki-ссылки. Всё, что может
// вывести за пределы папки (../, абсолютные пути, симлинки), отсекается здесь,
// а не в обработчиках — иначе один забытый вызов открывает весь диск.
package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Note — одна заметка в списке.
type Note struct {
	Path  string    `json:"path"`  // относительно корня, всегда через /
	Title string    `json:"title"` // имя файла без .md
	Dir   string    `json:"dir"`   // папка ("" для корня)
	Mod   time.Time `json:"mod"`
	Size  int64     `json:"size"`
}

// Hit — совпадение при поиске.
type Hit struct {
	Path  string `json:"path"`
	Title string `json:"title"`
	Line  int    `json:"line"`
	Text  string `json:"text"`
	// File — совпадение не по заметке, а по файлу-вложению (например .pdf):
	// Line и Text пустуют, открывать надо /files/, а не /n/.
	File bool `json:"file,omitempty"`
}

// ErrNotFound — файла нет.
var ErrNotFound = errors.New("заметка не найдена")

// ErrBadPath — путь пытается выйти из vault.
var ErrBadPath = errors.New("недопустимый путь")

// Vault — папка заметок.
type Vault struct {
	Root string // абсолютный путь на диске
	// UID/GID, если заданы, выставляются на созданные и перезаписанные файлы:
	// демон работает от root, а редактировать по SSH удобнее от mobile.
	UID int
	GID int
}

// New проверяет, что root существует и является папкой.
//
// Корень сразу раскрывается через EvalSymlinks. На iOS /var — симлинк на
// /private/var, а Abs() сравнивает реальный путь файла (тоже раскрытый) с
// корнем: без этого любая заметка в /var/mobile/... считалась бы «вне vault» и
// отдавала 500. На Windows/macOS, где симлинков в пути нет, поведение то же.
func New(root string) (*Vault, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("папка заметок %s: %w", abs, err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%s — не папка", abs)
	}
	return &Vault{Root: abs, UID: -1, GID: -1}, nil
}

// Clean приводит пользовательский путь к виду "a/b/c.md" и проверяет границы.
// Возвращает путь относительно корня с разделителями /.
func (v *Vault) Clean(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	rel = strings.ReplaceAll(rel, "\\", "/")
	if rel == "" {
		return "", ErrBadPath
	}
	// Любой сегмент ".." — попытка выйти наружу, даже если path.Clean его
	// схлопнул бы: "a/../../x" не должен молча превращаться в "x".
	for _, part := range strings.Split(rel, "/") {
		if part == ".." {
			return "", ErrBadPath
		}
	}
	rel = strings.TrimPrefix(rel, "/")
	// path.Clean на "/"+rel не даёт выйти вверх: ".." упирается в корень,
	// после чего мы отдельно ловим пустой и ".."-хвост.
	clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", ErrBadPath
	}
	return clean, nil
}

// Abs возвращает путь на диске и проверяет, что он внутри корня — в том числе
// после раскрытия симлинков. Если файла ещё нет, проверяется существующий
// родительский каталог.
func (v *Vault) Abs(rel string) (string, error) {
	clean, err := v.Clean(rel)
	if err != nil {
		return "", err
	}
	full := filepath.Join(v.Root, filepath.FromSlash(clean))
	if !within(v.Root, full) {
		return "", ErrBadPath
	}
	// Симлинк внутри vault может указывать куда угодно: проверяем реальный путь.
	check := full
	if _, err := os.Lstat(check); err != nil {
		check = filepath.Dir(full)
	}
	if real, err := filepath.EvalSymlinks(check); err == nil {
		if !within(v.Root, real) {
			return "", ErrBadPath
		}
	}
	return full, nil
}

// within сообщает, лежит ли p внутри root (или равен ему).
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

// skipDir — служебные каталоги, которые не показываем и не индексируем.
func skipDir(name string) bool {
	switch name {
	case ".obsidian", ".trash", ".git", "node_modules", ".DS_Store", ".stversions":
		return true
	}
	return strings.HasPrefix(name, ".")
}

// List обходит vault и возвращает заметки, свежие сверху.
func (v *Vault) List() ([]Note, error) {
	var out []Note
	err := filepath.WalkDir(v.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// Один нечитаемый каталог не должен ронять весь список.
			if d != nil && d.IsDir() && p != v.Root {
				return fs.SkipDir
			}
			return nil
		}
		if p == v.Root {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if skipDir(name) {
				return fs.SkipDir
			}
			return nil
		}
		if skipDir(name) || !strings.EqualFold(filepath.Ext(name), ".md") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(v.Root, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		dir := path.Dir(rel)
		if dir == "." {
			dir = ""
		}
		out = append(out, Note{
			Path:  rel,
			Title: strings.TrimSuffix(name, filepath.Ext(name)),
			Dir:   dir,
			Mod:   info.ModTime(),
			Size:  info.Size(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Mod.Equal(out[j].Mod) {
			return out[i].Path < out[j].Path
		}
		return out[i].Mod.After(out[j].Mod)
	})
	return out, nil
}

// walkFiles возвращает все обычные файлы vault (не только .md) — нужно, чтобы
// находить вложения по имени: ![[photo.png]] без пути.
func (v *Vault) walkFiles() ([]string, error) {
	var out []string
	err := filepath.WalkDir(v.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() && p != v.Root {
				return fs.SkipDir
			}
			return nil
		}
		if p == v.Root {
			return nil
		}
		if d.IsDir() {
			if skipDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if skipDir(d.Name()) {
			return nil
		}
		if rel, err := filepath.Rel(v.Root, p); err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out, err
}

// Read читает заметку. Только markdown: остальное отдаётся как файл.
func (v *Vault) Read(rel string) (string, error) {
	full, err := v.Abs(rel)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	}
	// BOM прилетает из редакторов Windows. С ним первая строка «# Заголовок»
	// становится абзацем, и заметка теряет заголовок.
	return strings.TrimPrefix(string(b), "\ufeff"), nil
}

// Write атомарно перезаписывает заметку: временный файл в том же каталоге,
// fsync, rename. Читатель никогда не увидит половину файла.
func (v *Vault) Write(rel, content string) error {
	if !strings.EqualFold(path.Ext(rel), ".md") {
		return fmt.Errorf("писать можно только .md: %s", rel)
	}
	content = strings.TrimPrefix(content, "\ufeff")
	return v.writeBytes(rel, []byte(content))
}

// writeBytes — та же атомарная запись, но байт в байт: чекбокс меняет один
// символ в файле, и переписывать заодно BOM или CRLF нельзя — иначе Obsidian
// увидит «изменён весь файл», а синхронизация начнёт гонять его между
// устройствами.
func (v *Vault) writeBytes(rel string, b []byte) error {
	full, err := v.Abs(rel)
	if err != nil {
		return err
	}
	if err := v.mkdirAll(filepath.Dir(full)); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), ".vault-*"+filepath.Ext(full))
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// 0644: файл должен читаться и снаружи (scp/Filza), запись — только у владельца.
	if err := os.Chmod(name, 0o644); err != nil {
		return err
	}
	v.chown(name)
	if err := os.Rename(name, full); err != nil {
		return err
	}
	return nil
}

// taskLineRe — строка списка с чекбоксом: «- [ ]», «* [x]», «1. [ ]».
var taskLineRe = regexp.MustCompile(`^(\s*(?:[-*+]|\d+[.)])\s+\[)([ xX])(\])`)

// ErrNoTask — задачи с таким номером в заметке нет.
var ErrNoTask = errors.New("задача не найдена")

// SetTask ставит или снимает галочку у n-й (с нуля) задачи заметки. Меняется
// ровно один символ в строке: остальные байты файла, включая CRLF и BOM,
// остаются как были.
func (v *Vault) SetTask(rel string, n int, checked bool) error {
	full, err := v.Abs(rel)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	lines := strings.Split(string(raw), "\n")
	seen := 0
	for i, ln := range lines {
		m := taskLineRe.FindStringSubmatchIndex(ln)
		if m == nil {
			continue
		}
		if seen != n {
			seen++
			continue
		}
		mark := " "
		if checked {
			mark = "x"
		}
		lines[i] = ln[:m[4]] + mark + ln[m[5]:]
		return v.writeBytes(rel, []byte(strings.Join(lines, "\n")))
	}
	return ErrNoTask
}

// mkdirAll создаёт каталоги под vault и раздаёт им права.
func (v *Vault) mkdirAll(dir string) error {
	if !within(v.Root, dir) {
		return ErrBadPath
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	v.chown(dir)
	return nil
}

func (v *Vault) chown(p string) {
	if v.UID >= 0 || v.GID >= 0 {
		_ = os.Chown(p, v.UID, v.GID)
	}
}

// Create создаёт пустую заметку, если её ещё нет. Возвращает путь.
func (v *Vault) Create(rel string) (string, error) {
	rel = strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	if rel == "" {
		return "", ErrBadPath
	}
	if !strings.EqualFold(path.Ext(rel), ".md") {
		rel += ".md"
	}
	clean, err := v.Clean(rel)
	if err != nil {
		return "", err
	}
	full, err := v.Abs(clean)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(full); err == nil {
		return clean, nil
	}
	if err := v.mkdirAll(filepath.Dir(full)); err != nil {
		return "", err
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := fmt.Fprintf(f, "# %s\n\n", strings.TrimSuffix(path.Base(clean), path.Ext(clean))); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	v.chown(full)
	return clean, nil
}

// Search ищет подстроку по всем .md (по содержимому и по названию) и по
// именам файлов-вложений, без учёта регистра. Пустой запрос — ничего.
//
// Опция «слово:» (или «word:») меняет режим: остальное запроса — слова,
// которые ищутся по тексту заметок как целые слова (соседний символ — не
// буква: «слово:бас» найдёт «бас», но не «басня»). Несколько слов через
// пробел — заметка должна содержать их все; в результатах — строки, где
// встречается хоть одно из них.
func (v *Vault) Search(q string, limit int) ([]Hit, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	notes, err := v.List()
	if err != nil {
		return nil, err
	}
	for _, pfx := range []string{"слово:", "word:"} {
		if rest, ok := strings.CutPrefix(strings.ToLower(q), pfx); ok {
			return v.searchWords(notes, strings.Fields(rest), limit)
		}
	}
	needle := strings.ToLower(q)
	var hits []Hit
	// Сначала названия заметок и пути: человек, ищущий «ASP8024», ждёт
	// и конспект в подпапке, и PDF-руководство — даже если слова нет в тексте.
	for _, n := range notes {
		if strings.Contains(strings.ToLower(n.Title), needle) ||
			strings.Contains(strings.ToLower(n.Dir), needle) ||
			strings.Contains(strings.ToLower(n.Path), needle) {
			hits = append(hits, Hit{Path: n.Path, Title: n.Title})
			if len(hits) >= limit {
				return hits, nil
			}
		}
	}
	for _, n := range notes {
		full, err := v.Abs(n.Path)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		// Крупные файлы не индексируем: это личный vault, а не поисковик.
		if len(b) > 4<<20 {
			continue
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(strings.ToLower(line), needle) {
				hits = append(hits, Hit{
					Path:  n.Path,
					Title: n.Title,
					Line:  i + 1,
					Text:  strings.TrimSpace(line),
				})
				break // одна строка на файл: список должен остаться списком
			}
		}
		if len(hits) >= limit {
			break
		}
	}
	// Файлы-вложения (.pdf, картинки…) по имени.
	files, err := v.walkFiles()
	if err == nil {
		for _, p := range files {
			if strings.EqualFold(path.Ext(p), ".md") {
				continue
			}
			if strings.Contains(strings.ToLower(p), needle) {
				hits = append(hits, Hit{
					Path:  p,
					Title: strings.TrimSuffix(path.Base(p), path.Ext(p)) + path.Ext(p),
					Text:  path.Dir(p),
					File:  true,
				})
				if len(hits) >= limit {
					break
				}
			}
		}
	}
	return hits, nil
}

// searchWords — режим «слово:»: все перечисленные слова должны встретиться в
// тексте заметки как целые слова; в хиты идут строки с любым из них.
// Границы слова проверяем по юникоду, а не по \b: для кириллицы \b в Go не
// работает (ASCII-only), а «слово:бас» не должно находить «басню».
func (v *Vault) searchWords(notes []Note, terms []string, limit int) ([]Hit, error) {
	if len(terms) == 0 {
		return nil, nil
	}
	var hits []Hit
	for _, n := range notes {
		full, err := v.Abs(n.Path)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		// Крупные файлы не индексируем: это личный vault, а не поисковик.
		if len(b) > 4<<20 {
			continue
		}
		orig := string(b)
		low := strings.ToLower(orig)
		if !containsAllWords(low, terms) {
			continue
		}
		for i, line := range strings.Split(orig, "\n") {
			if !containsAnyWord(strings.ToLower(line), terms) {
				continue
			}
			hits = append(hits, Hit{
				Path:  n.Path,
				Title: n.Title,
				Line:  i + 1,
				Text:  strings.TrimSpace(line),
			})
			if len(hits) >= limit {
				return hits, nil
			}
		}
	}
	return hits, nil
}

// containsAllWords — каждое слово встречается в тексте как целое слово.
func containsAllWords(low string, terms []string) bool {
	for _, t := range terms {
		if !containsWord(low, t) {
			return false
		}
	}
	return true
}

// containsAnyWord — хоть одно из слов встречается как целое слово.
func containsAnyWord(low string, terms []string) bool {
	for _, t := range terms {
		if containsWord(low, t) {
			return true
		}
	}
	return false
}

// containsWord ищет word в нижнерегистровом low так, чтобы по краям
// совпадения стояли не-буквы (начало/конец строки, пробел, пунктуация,
// цифры — цифра буквой не считается).
func containsWord(low, word string) bool {
	if word == "" {
		return false
	}
	for i := 0; i+len(word) <= len(low); {
		p := strings.Index(low[i:], word)
		if p < 0 {
			return false
		}
		p += i
		before, after := true, true
		if r, _ := utf8.DecodeLastRuneInString(low[:p]); unicode.IsLetter(r) {
			before = false
		}
		if r, _ := utf8.DecodeRuneInString(low[p+len(word):]); unicode.IsLetter(r) {
			after = false
		}
		if before && after {
			return true
		}
		_, sz := utf8.DecodeRuneInString(low[p:])
		i = p + sz
	}
	return false
}

// Index строит карту «имя без .md в нижнем регистре» → пути. По ней
// резолвятся [[wiki-ссылки]] в стиле Obsidian: по имени файла, а не по пути.
func (v *Vault) Index() (map[string][]string, error) {
	notes, err := v.List()
	if err != nil {
		return nil, err
	}
	idx := make(map[string][]string, len(notes))
	for _, n := range notes {
		key := strings.ToLower(n.Title)
		idx[key] = append(idx[key], n.Path)
	}
	return idx, nil
}

// Resolve находит заметку по тексту ссылки. from — путь заметки, из которой
// идёт ссылка (для относительных путей). Возвращает "" если не нашлось.
func (v *Vault) Resolve(target, from string) string {
	idx, _ := v.Index()
	return v.resolve(target, from, idx)
}

// resolve — то же, но с готовым индексом: при рендере заметки ссылок сотни, и
// обходить vault на каждую (это было 4.5 с на телефоне) нельзя.
func (v *Vault) resolve(target, from string, idx map[string][]string) string {
	target = strings.TrimSpace(target)
	if i := strings.IndexAny(target, "#^"); i >= 0 {
		target = target[:i]
	}
	target = strings.TrimSpace(strings.TrimPrefix(target, "/"))
	if target == "" {
		return ""
	}
	if !strings.EqualFold(path.Ext(target), ".md") {
		target += ".md"
	}
	var candidates []string
	if from != "" {
		candidates = append(candidates, path.Join(path.Dir(from), target))
	}
	candidates = append(candidates, target)
	for _, c := range candidates {
		clean, err := v.Clean(c)
		if err != nil {
			continue
		}
		full, err := v.Abs(clean)
		if err != nil {
			continue
		}
		if st, err := os.Stat(full); err == nil && !st.IsDir() {
			// На Windows и macOS файловая система не различает регистр, и
			// Stat("дом.md") найдёт "Дом.md". Нам нужен настоящий регистр:
			// иначе ссылка уедет на /n/дом.md и сломается на Linux/в архиве.
			if exactName(full) {
				return clean
			}
		}
	}
	// Регистр в Obsidian не важен: ищем по имени без расширения.
	key := strings.ToLower(strings.TrimSuffix(path.Base(target), path.Ext(target)))
	matches := idx[key]
	if len(matches) == 0 {
		// Последний шанс: путь без учёта регистра.
		want := strings.ToLower(target)
		for _, n := range idx {
			for _, p := range n {
				if strings.ToLower(p) == want {
					return p
				}
			}
		}
		return ""
	}
	// Одноимённые заметки: предпочитаем ту, что ближе к текущей папке.
	best := matches[0]
	bestLen := -1
	for _, m := range matches {
		common := commonPrefixLen(path.Dir(from), path.Dir(m))
		if common > bestLen {
			best, bestLen = m, common
		}
	}
	return best
}

// exactName проверяет, что файл записан ровно так, как в пути (регистр важен).
func exactName(full string) bool {
	dir, base := filepath.Split(full)
	entries, err := os.ReadDir(filepath.Clean(dir))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Name() == base {
			return true
		}
	}
	return false
}

func commonPrefixLen(a, b string) int {
	as := strings.Split(a, "/")
	bs := strings.Split(b, "/")
	n := 0
	for n < len(as) && n < len(bs) && as[n] == bs[n] {
		n++
	}
	return n
}

// Backlinks возвращает заметки, которые ссылаются на rel.
func (v *Vault) Backlinks(rel string) ([]Note, error) {
	notes, err := v.List()
	if err != nil {
		return nil, err
	}
	// Индекс строится один раз на весь проход: иначе каждая ссылка в каждой
	// заметке заново обходила бы весь vault.
	idx, err := v.Index()
	if err != nil {
		return nil, err
	}
	self := strings.TrimSuffix(path.Base(rel), path.Ext(rel))
	selfLow := strings.ToLower(self)
	var out []Note
	for _, n := range notes {
		if n.Path == rel {
			continue
		}
		full, err := v.Abs(n.Path)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil || len(b) > 1<<20 {
			continue
		}
		if linksTo(string(b), selfLow, v, n.Path, rel, idx) {
			out = append(out, n)
		}
	}
	return out, nil
}

// ---------- корзина и перемещение ----------

// trashDir — служебный каталог корзины в корне vault. Из дерева, поиска и
// индекса он уже вырезан skipDir.
const trashDir = ".trash"

// inTrash сообщает, лежит ли очищенный путь в корзине.
func inTrash(clean string) bool {
	return clean == trashDir || strings.HasPrefix(clean, trashDir+"/")
}

// Delete убирает файл в корзину: тот переезжает в .trash с сохранением
// относительного пути, при занятом имени к нему добавляется суффикс
// -YYYYMMDD-HHMMSS перед расширением. Безвозвратного удаления здесь нет —
// для этого есть Purge.
func (v *Vault) Delete(rel string) error {
	clean, err := v.Clean(rel)
	if err != nil {
		return err
	}
	if inTrash(clean) {
		return fmt.Errorf("%s уже в корзине", clean)
	}
	full, err := v.Abs(clean)
	if err != nil {
		return err
	}
	st, err := os.Stat(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("%s — каталог, его так не удаляют", clean)
	}
	dst, err := v.trashDst(clean)
	if err != nil {
		return err
	}
	fullDst, err := v.Abs(dst)
	if err != nil {
		return err
	}
	if err := v.mkdirAll(filepath.Dir(fullDst)); err != nil {
		return err
	}
	if err := os.Rename(full, fullDst); err != nil {
		return err
	}
	// Rename сохраняет прежнее mtime, а корзина показывает «когда удалён»
	// именно по нему — пишем текущее время.
	now := time.Now()
	if err := os.Chtimes(fullDst, now, now); err != nil {
		return err
	}
	v.chown(fullDst)
	return nil
}

// trashDst выбирает свободное имя внутри корзины: относительный путь
// сохраняется, при занятом имени — суффикс -YYYYMMDD-HHMMSS перед расширением
// (повторы в ту же секунду нумеруются).
func (v *Vault) trashDst(rel string) (string, error) {
	dst := trashDir + "/" + rel
	full, err := v.Abs(dst)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(full); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return dst, nil
		}
		return "", err
	}
	stamp := time.Now().Format("20060102-150405")
	ext := path.Ext(rel)
	base := strings.TrimSuffix(rel, ext)
	for i := 0; ; i++ {
		dst = trashDir + "/" + base + "-" + stamp
		if i > 0 {
			dst += fmt.Sprintf("-%d", i)
		}
		dst += ext
		if full, err = v.Abs(dst); err != nil {
			return "", err
		}
		if _, err := os.Stat(full); errors.Is(err, fs.ErrNotExist) {
			return dst, nil
		}
	}
}

// freePath добавляет к занятому имени « (2)», « (3)»… перед расширением, пока
// имя не освободится.
func (v *Vault) freePath(rel string) string {
	full, err := v.Abs(rel)
	if err != nil {
		return rel
	}
	if _, err := os.Stat(full); err != nil {
		return rel // свободно (или не проверяется — пусть Rename ответит)
	}
	ext := path.Ext(rel)
	base := strings.TrimSuffix(rel, ext)
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if full, err = v.Abs(cand); err != nil {
			return rel
		}
		if _, err := os.Stat(full); errors.Is(err, fs.ErrNotExist) {
			return cand
		}
	}
}

// Move переносит заметку в другую папку, имя файла сохраняется; при конфликте
// к нему добавляется « (2)», « (3)»… Возвращает новый относительный путь.
//
// Ограничения: только .md и только в существующую папку внутри vault; корзину
// перемещениями не трогаем.
func (v *Vault) Move(rel, newDir string) (string, error) {
	clean, err := v.Clean(rel)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(path.Ext(clean), ".md") {
		return "", fmt.Errorf("перемещать можно только .md: %s", clean)
	}
	if inTrash(clean) {
		return "", fmt.Errorf("%s в корзине, сначала восстанови", clean)
	}
	var dir string
	if strings.TrimSpace(newDir) != "" {
		if dir, err = v.Clean(newDir); err != nil {
			return "", err
		}
		if inTrash(dir) {
			return "", fmt.Errorf("в корзину перемещать нельзя: %s", dir)
		}
		fullDir, err := v.Abs(dir)
		if err != nil {
			return "", err
		}
		st, err := os.Stat(fullDir)
		if err != nil {
			return "", fmt.Errorf("папка-приёмник %s: %w", dir, err)
		}
		if !st.IsDir() {
			return "", fmt.Errorf("%s — не папка", dir)
		}
	}
	if path.Dir(clean) == dir {
		return clean, nil // уже на месте
	}
	dst := path.Base(clean)
	if dir != "" {
		dst = dir + "/" + dst
	}
	dst = v.freePath(dst)
	fullSrc, err := v.Abs(clean)
	if err != nil {
		return "", err
	}
	fullDst, err := v.Abs(dst)
	if err != nil {
		return "", err
	}
	if err := os.Rename(fullSrc, fullDst); err != nil {
		return "", err
	}
	v.chown(fullDst)
	return dst, nil
}

// TrashItem — файл, лежащий в корзине.
type TrashItem struct {
	Path string // путь от корня vault, начинается с .trash/
	Size int64
	Mod  time.Time // время удаления (его пишет Delete)
}

// Trash перечисляет содержимое корзины, недавно удалённые сверху.
func (v *Vault) Trash() ([]TrashItem, error) {
	var out []TrashItem
	err := filepath.WalkDir(filepath.Join(v.Root, trashDir), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil // корзины может и не быть
		}
		rel, err := filepath.Rel(v.Root, p)
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		out = append(out, TrashItem{Path: filepath.ToSlash(rel), Size: info.Size(), Mod: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mod.After(out[j].Mod) })
	return out, nil
}

// Restore возвращает файл из корзины на исходное место. При занятом имени к
// нему добавляется « (2)». Возвращает новый относительный путь.
func (v *Vault) Restore(rel string) (string, error) {
	clean, err := v.Clean(rel)
	if err != nil {
		return "", err
	}
	if clean == trashDir || !inTrash(clean) {
		return "", fmt.Errorf("%s не в корзине", clean)
	}
	fullSrc, err := v.Abs(clean)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(fullSrc); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	} else if st.IsDir() {
		return "", fmt.Errorf("%s — каталог, его так не восстанавливают", clean)
	}
	orig := strings.TrimPrefix(clean, trashDir+"/")
	dst := v.freePath(orig)
	fullDst, err := v.Abs(dst)
	if err != nil {
		return "", err
	}
	// Папку исходного места могли удалить вместе с заметкой.
	if err := v.mkdirAll(filepath.Dir(fullDst)); err != nil {
		return "", err
	}
	if err := os.Rename(fullSrc, fullDst); err != nil {
		return "", err
	}
	v.chown(fullDst)
	return dst, nil
}

// EmptyTrash удаляет всё содержимое корзины навсегда и возвращает число
// удалённых файлов. Сама `.trash` остаётся: её может не быть вовсе — это не
// ошибка, а пустая корзина.
func (v *Vault) EmptyTrash() (int, error) {
	trashRoot := filepath.Join(v.Root, trashDir)
	var dirs []string
	n := 0
	err := filepath.WalkDir(trashRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			if p != trashRoot {
				dirs = append(dirs, p)
			}
			return nil
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		n++
		return nil
	})
	if err != nil {
		return n, err
	}
	// Опустевшие подпапки — от самых глубоких к корню.
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Remove(dirs[i])
	}
	return n, nil
}

// Purge удаляет файл из корзины по-настоящему, безвозвратно.
func (v *Vault) Purge(rel string) error {
	clean, err := v.Clean(rel)
	if err != nil {
		return err
	}
	if clean == trashDir || !inTrash(clean) {
		return fmt.Errorf("%s не в корзине", clean)
	}
	full, err := v.Abs(clean)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	// Опустевшие подпапки корзины подчищаем.
	for d := path.Dir(clean); d != trashDir && inTrash(d); d = path.Dir(d) {
		fullDir, err := v.Abs(d)
		if err != nil || os.Remove(fullDir) != nil {
			break
		}
	}
	return nil
}

// linksTo — грубая, но предсказуемая проверка: ищем [[имя или [[путь в тексте.
func linksTo(src, selfLow string, v *Vault, from, target string, idx map[string][]string) bool {
	s := strings.ToLower(src)
	for i := 0; ; {
		j := strings.Index(s[i:], "[[")
		if j < 0 {
			return false
		}
		j += i
		k := strings.Index(s[j+2:], "]]")
		if k < 0 {
			return false
		}
		ref := s[j+2 : j+2+k]
		ref = strings.TrimSpace(strings.TrimPrefix(ref, "!"))
		if p := strings.IndexAny(ref, "#^|"); p >= 0 {
			ref = strings.TrimSpace(ref[:p])
		}
		if ref == selfLow || strings.TrimSuffix(path.Base(ref), ".md") == selfLow {
			return true
		}
		// Ссылка могла быть записана путём: [[Папка/Заметка]].
		for _, cand := range []string{ref, ref + ".md"} {
			if v.resolve(cand, from, idx) == target {
				return true
			}
		}
		i = j + 2 + k + 2
	}
}

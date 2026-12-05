package vault

// files.go — операции файлового менеджера для веб-интерфейса: мгновенное
// создание Untitled, переименование, дублирование, перемещение папок,
// удаление непустой папки с подтверждением, обнаружение конфликтов при
// сохранении и block-id для ссылок на абзац.
//
// Всё, что трогает диск, идёт через те же Clean/Abs, что и остальной пакет:
// правила «ничего вне корня» и «никаких ../» живут в одном месте. Ошибки
// различаются по смыслу (ErrExists/ErrConflict/ErrNotEmpty), чтобы HTTP-слой
// отдавал 409/400, а интерфейс не показывал ложный успех.

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	// ErrExists — приёмник занят: перезаписывать чужой файл молча нельзя.
	ErrExists = errors.New("файл или папка с таким именем уже есть")
	// ErrConflict — файл изменили снаружи после того, как его открыли.
	ErrConflict = errors.New("файл изменён извне")
	// ErrNotEmpty — папка не пуста, для удаления нужно подтверждение.
	ErrNotEmpty = errors.New("папка не пуста")
)

// Stat отдаёт информацию о файле внутри vault.
func (v *Vault) Stat(rel string) (os.FileInfo, error) {
	full, err := v.Abs(rel)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return st, nil
}

// WriteIfUnchanged пишет заметку, только если файл не менялся с момента
// baseMod. Нулевое baseMod отключает проверку (создание нового файла).
// Сравнение — с точностью файловой системы: на iOS/Android mtime бывает
// секундным, поэтому допускается расхождение меньше секунды.
func (v *Vault) WriteIfUnchanged(rel, content string, baseMod time.Time) error {
	if !baseMod.IsZero() {
		st, err := v.Stat(rel)
		if err == nil {
			// Сравнение точное: APFS/F2FS/NTFS отдают наносекунды, а «допуск
			// на секунду» стирал бы реальные конфликты двух сохранений подряд.
			if !st.ModTime().Equal(baseMod) {
				return ErrConflict
			}
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return v.Write(rel, content)
}

// ValidName проверяет имя файла или папки (без пути): пустое, «.»/«..»,
// разделители, управляющие символы и зарезервированные для Windows знаки
// недопустимы. Скрытые имена (с точки) тоже запрещены — иначе через них
// можно было бы попасть в .obsidian или .trash.
func ValidName(name string) error {
	name = strings.TrimSpace(name)
	switch name {
	case "", ".", "..":
		return fmt.Errorf("пустое имя")
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) {
		return fmt.Errorf("в имени нельзя использовать / \\ : * ? \" < > |")
	}
	if strings.HasPrefix(name, ".") {
		return fmt.Errorf("имя не может начинаться с точки")
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return fmt.Errorf("имя не может заканчиваться точкой или пробелом")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("управляющие символы в имени недопустимы")
		}
		// Невидимые и bidi-управляющие: имя выглядит нормально, но файл
		// потом не найти ни поиском, ни в терминале.
		if (r >= 0x200B && r <= 0x200F) || (r >= 0x202A && r <= 0x202E) || r == 0x2060 || r == 0xFEFF {
			return fmt.Errorf("невидимые символы в имени недопустимы")
		}
	}
	if utf8.RuneCountInString(name) > 180 {
		return fmt.Errorf("имя слишком длинное")
	}
	if len(name) > 200 {
		return fmt.Errorf("имя слишком длинное в байтах")
	}
	// Зарезервированные имена Windows: CON, PRN, AUX, NUL, COM1–9, LPT1–9,
	// в том числе с расширением («con.md»). На APFS они допустимы, но файл
	// потом не открыть на Windows, поэтому просим префикс «_».
	base := name
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return fmt.Errorf("имя %q зарезервировано Windows", name)
	}
	return nil
}

// noteFileName приводит имя заметки к виду «Имя.md»: пользователь может
// написать и «Имя», и «Имя.md», но «Имя.md.md» получиться не должно.
func noteFileName(name string) (string, error) {
	name = strings.TrimSpace(name)
	// Снимаем все хвосты .md: «Имя.md.md» от повторного нажатия не должен
	// превращаться в файл с двойным расширением.
	for strings.EqualFold(path.Ext(name), ".md") {
		name = name[:len(name)-len(".md")]
	}
	if err := ValidName(name); err != nil {
		return "", err
	}
	return name + ".md", nil
}

// joinDir склеивает папку и имя, не оставляя ведущего слэша.
func joinDir(dir, name string) string {
	dir = strings.Trim(strings.TrimSpace(strings.ReplaceAll(dir, "\\", "/")), "/")
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// createEmpty создаёт пустой файл .md (или любой другой) без шаблона.
func (v *Vault) createEmpty(rel string) (string, error) {
	clean, err := v.Clean(rel)
	if err != nil {
		return "", err
	}
	full, err := v.Abs(clean)
	if err != nil {
		return "", err
	}
	if err := v.mkdirAll(filepath.Dir(full)); err != nil {
		return "", err
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", ErrExists
		}
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	v.chown(full)
	return clean, nil
}

// CreateUnique создаёт в папке dir пустую заметку с ближайшим свободным
// именем: «Untitled.md», «Untitled 1.md», «Untitled 2.md»...
// Пустая заметка, а не шаблон с заголовком: пользователь сразу печатает текст.
func (v *Vault) CreateUnique(dir, base string) (string, error) {
	dir = strings.Trim(strings.TrimSpace(strings.ReplaceAll(dir, "\\", "/")), "/")
	if dir != "" {
		if _, err := v.Clean(dir); err != nil {
			return "", err
		}
		if st, err := v.Stat(dir); err != nil {
			return "", fmt.Errorf("папка %s: %w", dir, err)
		} else if !st.IsDir() {
			return "", fmt.Errorf("%s — не папка", dir)
		}
	}
	for i := 0; i < 10000; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s %d", base, i)
		}
		rel := joinDir(dir, name+".md")
		full, err := v.Abs(rel)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(full); errors.Is(err, fs.ErrNotExist) {
			return v.createEmpty(rel)
		}
	}
	return "", fmt.Errorf("не удалось подобрать свободное имя")
}

// MkdirUnique создаёт папку с ближайшим свободным именем
// («Untitled folder», «Untitled folder 1»...).
func (v *Vault) MkdirUnique(parent, base string) (string, error) {
	parent = strings.Trim(strings.TrimSpace(strings.ReplaceAll(parent, "\\", "/")), "/")
	if parent != "" {
		if _, err := v.Clean(parent); err != nil {
			return "", err
		}
	}
	for i := 0; i < 10000; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s %d", base, i)
		}
		rel := joinDir(parent, name)
		full, err := v.Abs(rel)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(full); errors.Is(err, fs.ErrNotExist) {
			if err := v.mkdirAll(full); err != nil {
				return "", err
			}
			return rel, nil
		}
	}
	return "", fmt.Errorf("не удалось подобрать свободное имя папки")
}

// Rename переименовывает файл или папку в пределах её каталога. Для заметок
// расширение .md можно не писать; менять расширение (сделать .txt) нельзя.
// Существующий приёмник не перезаписывается — ErrExists.
func (v *Vault) Rename(rel, newName string) (string, error) {
	clean, err := v.Clean(rel)
	if err != nil {
		return "", err
	}
	if inTrash(clean) {
		return "", fmt.Errorf("в корзине переименовывать нельзя")
	}
	full, err := v.Abs(clean)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	}
	dir := path.Dir(clean)
	if dir == "." {
		dir = ""
	}
	typed := strings.TrimSpace(newName)
	var name string
	if st.IsDir() {
		if err := ValidName(typed); err != nil {
			return "", err
		}
		name = typed
	} else {
		ext := path.Ext(clean)
		typedExt := path.Ext(typed)
		if strings.EqualFold(ext, ".md") {
			if typedExt != "" && !strings.EqualFold(typedExt, ".md") {
				return "", fmt.Errorf("расширение менять нельзя: %s", ext)
			}
			if name, err = noteFileName(typed); err != nil {
				return "", err
			}
		} else {
			if typedExt != "" && !strings.EqualFold(typedExt, ext) {
				return "", fmt.Errorf("расширение менять нельзя: %s", ext)
			}
			base := typed
			if typedExt != "" {
				base = strings.TrimSuffix(typed, typedExt)
			}
			if err := ValidName(base); err != nil {
				return "", err
			}
			name = base + ext
		}
	}
	dst := joinDir(dir, name)
	if dst == clean {
		return clean, nil
	}
	fullDst, err := v.Abs(dst)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(fullDst); err == nil {
		return "", ErrExists
	}
	if err := os.Rename(full, fullDst); err != nil {
		return "", err
	}
	v.chown(fullDst)
	return dst, nil
}

// Duplicate копирует файл рядом с оригиналом, подбирая свободное имя
// («Имя (2).md»). Папки не дублируются: это редкая и опасная операция.
func (v *Vault) Duplicate(rel string) (string, error) {
	clean, err := v.Clean(rel)
	if err != nil {
		return "", err
	}
	if inTrash(clean) {
		return "", fmt.Errorf("в корзине дублировать нельзя")
	}
	full, err := v.Abs(clean)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	}
	if st.IsDir() {
		return "", fmt.Errorf("папки не дублируются")
	}
	dst := v.freePath(clean)
	fullDst, err := v.Abs(dst)
	if err != nil {
		return "", err
	}
	src, err := os.Open(full)
	if err != nil {
		return "", err
	}
	defer src.Close()
	out, err := os.OpenFile(fullDst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm())
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		os.Remove(fullDst)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(fullDst)
		return "", err
	}
	v.chown(fullDst)
	return dst, nil
}

// MovePath переносит файл ИЛИ папку в другую папку с сохранением имени.
// Для папки проверяется, что приёмник не лежит внутри неё самой: иначе
// os.Rename переставил бы каталог внутрь себя и дерево бы «пропало».
func (v *Vault) MovePath(rel, newDir string) (string, error) {
	clean, err := v.Clean(rel)
	if err != nil {
		return "", err
	}
	if inTrash(clean) {
		return "", fmt.Errorf("%s в корзине, сначала восстанови", clean)
	}
	st, err := v.Stat(clean)
	if err != nil {
		return "", err
	}
	var dir string
	if strings.TrimSpace(newDir) != "" {
		if dir, err = v.Clean(newDir); err != nil {
			return "", err
		}
		if inTrash(dir) {
			return "", fmt.Errorf("в корзину перемещать нельзя: %s", dir)
		}
		dst, err := v.Stat(dir)
		if err != nil {
			return "", fmt.Errorf("папка-приёмник %s: %w", dir, err)
		}
		if !dst.IsDir() {
			return "", fmt.Errorf("%s — не папка", dir)
		}
	}
	if st.IsDir() {
		if dir == clean || strings.HasPrefix(dir, clean+"/") {
			return "", fmt.Errorf("нельзя переместить папку внутрь себя")
		}
	}
	if path.Dir(clean) == dir {
		return clean, nil
	}
	dstRel := joinDir(dir, path.Base(clean))
	fullSrc, err := v.Abs(clean)
	if err != nil {
		return "", err
	}
	fullDst, err := v.Abs(dstRel)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(fullDst); err == nil {
		if st.IsDir() {
			return "", ErrExists
		}
		// Заметку с занятым именем переносим с суффиксом — как раньше (Move).
		dstRel = v.freePath(dstRel)
		if fullDst, err = v.Abs(dstRel); err != nil {
			return "", err
		}
	}
	if err := os.Rename(fullSrc, fullDst); err != nil {
		return "", err
	}
	v.chown(fullDst)
	return dstRel, nil
}

// DeleteTree убирает файл или папку в корзину. Непустую папку удаляем только
// при confirm=true: интерфейс спрашивает явно и показывает, что внутри.
// Возвращает путь в корзине.
func (v *Vault) DeleteTree(rel string, confirm bool) (string, error) {
	clean, err := v.Clean(rel)
	if err != nil {
		return "", err
	}
	if inTrash(clean) {
		return "", fmt.Errorf("%s уже в корзине", clean)
	}
	st, err := v.Stat(clean)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		if err := v.Delete(clean); err != nil {
			return "", err
		}
		return trashDir + "/" + clean, nil
	}
	// Непустую папку — только с подтверждением.
	if !confirm {
		if n, err := countEntries(mustAbs(v, clean)); err == nil && n > 0 {
			return "", fmt.Errorf("%w: внутри %d элем.", ErrNotEmpty, n)
		}
	}
	dst, err := v.trashDst(clean)
	if err != nil {
		return "", err
	}
	fullDst, err := v.Abs(dst)
	if err != nil {
		return "", err
	}
	if err := v.mkdirAll(filepath.Dir(fullDst)); err != nil {
		return "", err
	}
	if err := os.Rename(mustAbs(v, clean), fullDst); err != nil {
		return "", err
	}
	now := time.Now()
	_ = os.Chtimes(fullDst, now, now)
	v.chown(fullDst)
	return dst, nil
}

// countEntries считает элементы каталога (для подтверждения удаления).
func countEntries(dir string) (int, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	return len(ents), nil
}

// blockIDRe — block-id Obsidian в конце строки: « ^abc123».
var blockIDRe = regexp.MustCompile(`(?:\s|\r)\^([A-Za-z0-9][A-Za-z0-9_-]*)\s*$`)

// newBlockID — короткий идентификатор: буква + 5 hex-символов. Obsidian
// принимает любые [A-Za-z0-9-], и такая форма не сталкивается с годами и
// номерами версий, которые пользователь может написать сам.
func newBlockID() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("b%d", time.Now().UnixNano()%1e6)
	}
	return fmt.Sprintf("b%02x%02x%02x", b[0], b[1], b[2])
}

// EnsureBlockID дописывает block-id в конец блока source-строк [start,end]
// (1-based, как их отдаёт рендерер в data-line). Если id уже есть — возвращает
// его, ничего не меняя: повторное копирование ссылки не плодит маркеры.
func (v *Vault) EnsureBlockID(rel string, start, end int) (string, time.Time, error) {
	full, err := v.Abs(rel)
	if err != nil {
		return "", time.Time{}, err
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", time.Time{}, ErrNotFound
		}
		return "", time.Time{}, err
	}
	lines := strings.Split(string(raw), "\n")
	if start < 1 || end < start || end > len(lines) {
		return "", time.Time{}, ErrConflict
	}
	last := -1
	for i := end - 1; i >= start-1; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			last = i
			break
		}
	}
	if last < 0 {
		return "", time.Time{}, ErrConflict
	}
	if m := blockIDRe.FindStringSubmatch(lines[last]); m != nil {
		st, err := v.Stat(rel)
		if err != nil {
			return "", time.Time{}, err
		}
		return m[1], st.ModTime(), nil
	}
	id := newBlockID()
	line := lines[last]
	cr := ""
	if strings.HasSuffix(line, "\r") {
		cr = "\r"
		line = strings.TrimSuffix(line, "\r")
	}
	lines[last] = strings.TrimRight(line, " \t") + " ^" + id + cr
	if err := v.writeBytes(rel, []byte(strings.Join(lines, "\n"))); err != nil {
		return "", time.Time{}, err
	}
	st, err := v.Stat(rel)
	if err != nil {
		return "", time.Time{}, err
	}
	return id, st.ModTime(), nil
}

// RewriteWikiLinks обновляет [[старое]] → [[новое]] во всех заметках после
// переименования или переноса. Возвращает число заметок, которые изменились.
// Меняем только имя/путь внутри скобок, подпись после | и якорь после # не
// трогаем; сравнение без учёта регистра, как у самого резолвера ссылок.
func (v *Vault) RewriteWikiLinks(oldRel, newRel string) (int, error) {
	oldBase := strings.TrimSuffix(path.Base(oldRel), path.Ext(oldRel))
	newBase := strings.TrimSuffix(path.Base(newRel), path.Ext(newRel))
	oldPath := strings.TrimSuffix(oldRel, path.Ext(oldRel))
	newPath := strings.TrimSuffix(newRel, path.Ext(newRel))
	if oldBase == newBase && oldPath == newPath {
		return 0, nil
	}
	notes, err := v.List()
	if err != nil {
		return 0, err
	}
	changed := 0
	for _, n := range notes {
		full, err := v.Abs(n.Path)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil || len(b) > 4<<20 {
			continue
		}
		src := string(b)
		out := wikiRe.ReplaceAllStringFunc(src, func(m string) string {
			inner := m[2 : len(m)-2]
			if strings.HasPrefix(m, "!") {
				inner = m[3 : len(m)-2]
			}
			target := inner
			suffix := ""
			if i := strings.IndexAny(target, "|#"); i >= 0 {
				target, suffix = target[:i], target[i:]
			}
			switch {
			case strings.EqualFold(target, oldBase):
				target = newBase
			case strings.EqualFold(target, oldPath):
				target = newPath
			case strings.EqualFold(strings.TrimPrefix(target, "/"), oldPath):
				target = newPath
			default:
				return m
			}
			if strings.HasPrefix(m, "!") {
				return "![[" + target + suffix + "]]"
			}
			return "[[" + target + suffix + "]]"
		})
		if out == src {
			continue
		}
		if err := v.writeBytes(n.Path, []byte(out)); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}

package vault

// links.go — исходящие ссылки заметки: какие [[...]] в её исходнике и куда
// они резолвятся. Обратная сторона — Backlinks (кто ссылается сюда).
//
// Резолв идёт через тот же Index/resolve, что и рендер: ссылка «[[Имя]]»
// ищется по имени без .md, с приоритетом ближайшей папки. Один индекс на весь
// проход — иначе каждая ссылка обходила бы vault целиком.

import (
	"os"
	"strings"
)

// OutLink — одна исходящая ссылка заметки.
type OutLink struct {
	Title   string `json:"title"`             // как показать: имя цели (или текст ссылки)
	Path    string `json:"path,omitempty"`    // путь цели, пусто — не нашлась
	URL     string `json:"url,omitempty"`     // ссылка для UI (заполняет HTTP-слой)
	Embed   bool   `json:"embed,omitempty"`   // ![[...]] — вложение
	Missing bool   `json:"missing,omitempty"` // цель не найдена
}

// Outgoing возвращает исходящие ссылки заметки rel в порядке появления,
// без повторов. Ссылки на саму заметку пропускаются: это не «исходящая».
func (v *Vault) Outgoing(rel string) ([]OutLink, error) {
	clean, err := v.Clean(rel)
	if err != nil {
		return nil, err
	}
	full, err := v.Abs(clean)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	if len(b) > 4<<20 {
		return nil, nil
	}
	idx, err := v.Index()
	if err != nil {
		return nil, err
	}
	// Вложения в Index не попадают (там только .md), поэтому для картинок,
	// pdf и прочего держим отдельную карту «имя файла → путь».
	attachments := make(map[string]string)
	if files, err := v.walkFiles(); err == nil {
		for _, p := range files {
			if strings.EqualFold(pathExtOf(p), ".md") {
				continue
			}
			key := strings.ToLower(pathBase(p))
			if _, busy := attachments[key]; !busy {
				attachments[key] = p
			}
		}
	}

	src := string(b)
	var out []OutLink
	seen := make(map[string]bool)
	for _, m := range wikiRe.FindAllStringSubmatchIndex(src, -1) {
		whole := src[m[0]:m[1]]
		inner := src[m[2]:m[3]]
		embed := strings.HasPrefix(whole, "!")
		// Для разрешения отбрасываем подпись и якорь, для показа — тоже:
		// в списке ссылок нужен сам адресат.
		target := inner
		if i := strings.IndexAny(target, "|#"); i >= 0 {
			target = target[:i]
		}
		target = strings.TrimSpace(target)
		if target == "" {
			continue
		}
		resolved := v.resolve(target, clean, idx)
		if resolved == "" {
			resolved = attachments[strings.ToLower(pathBase(target))]
		}
		path := resolved
		key := path
		if key == "" {
			key = "?" + strings.ToLower(target)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		if path == clean {
			continue // ссылка на себя
		}
		link := OutLink{Title: strings.TrimSuffix(target, pathExtOf(target)), Embed: embed}
		if path != "" {
			link.Path = path
			if strings.EqualFold(pathExtOf(path), ".md") {
				link.Title = strings.TrimSuffix(pathBase(path), pathExtOf(path))
			} else {
				// У вложений расширение — часть имени: «clip.png», а не «clip».
				link.Title = pathBase(path)
			}
		} else {
			link.Missing = true
			link.Title = target
		}
		out = append(out, link)
	}
	return out, nil
}

// pathExtOf — расширение без пакета path: в этом файле он не нужен целиком.
func pathExtOf(p string) string {
	if i := strings.LastIndexByte(p, '.'); i > strings.LastIndexByte(p, '/') {
		return p[i:]
	}
	return ""
}

func pathBase(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}
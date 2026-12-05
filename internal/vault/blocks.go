package vault

// blocks.go — привязка HTML-блоков к строкам исходника.
//
// Зачем: ссылка «на абзац» в Obsidian — это ^block-id, который физически лежит
// в конце строки markdown-файла. Чтобы дописать его и не сломать документ,
// интерфейсу нужно знать, какие строки образуют блок, который пользователь
// видит на экране. Поэтому в режиме аннотирования каждый верхнеуровневый блок
// получает data-line="старт-конец" (1-based), а блок с готовым маркером — ещё
// id="^id" data-block="^id".
//
// Разметка идёт в два шага: при рендере перед блоком ставится HTML-комментарий
// <!--b:a-b[:id]-->, а атрибуты в тег вставляет applyBlockMarkers уже после
// callouts/math/подсветок. Иначе эти преобразования (они ищут «<blockquote>»,
// «<p>» и т.п.) перестают совпадать. Обычный рендер (Markdown) аннотаций не
// ставит вовсе — им пользуются тесты рендера; страница заметки и /api/preview
// идут через аннотированный вариант.
//
// Блок без ^block-id получает content-addressed якорь: «~» + 10 hex-символов
// FNV-1a от нормализованного исходного текста. Такой якорь не пишется в файл
// и доступен только в вебе — зато гость, у которого нет права записи, тоже
// может скопировать ссылку на абзац. «~» в начале гарантирует, что хэш не
// совпадёт с настоящим block-id Obsidian (тот обязан начинаться с буквы или
// цифры).

import (
	"bytes"
	"hash/fnv"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
)

// stripBlockIDs убирает « ^id» в конце строк и возвращает карту «номер строки
// (1-based) → id». Внутри fenced-кода маркеры не трогаем: там это часть кода.
func stripBlockIDs(src string) (string, map[int]string) {
	lines := strings.Split(src, "\n")
	ids := make(map[int]string)
	fence := ""
	for i, ln := range lines {
		trimmed := strings.TrimLeft(ln, " \t")
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		if m := blockIDRe.FindStringSubmatchIndex(ln); m != nil {
			ids[i+1] = ln[m[2]:m[3]]
			lines[i] = ln[:m[0]]
		}
	}
	return strings.Join(lines, "\n"), ids
}

// renderBlocks рендерит документ. annotate=false — штатный рендер целиком.
// annotate=true — по верхнеуровневым блокам с маркерами строк.
func renderBlocks(rd renderer.Renderer, w io.Writer, src []byte, doc ast.Node, ids map[int]string, annotate bool) error {
	if !annotate {
		return rd.Render(w, src, doc)
	}
	starts := lineStarts(src)
	var buf bytes.Buffer
	for child := doc.FirstChild(); child != nil; child = child.NextSibling() {
		buf.Reset()
		if err := rd.Render(&buf, src, child); err != nil {
			return err
		}
		start, end, ok := nodeLines(child, starts)
		if !ok {
			if _, err := w.Write(buf.Bytes()); err != nil {
				return err
			}
			continue
		}
		marker := "<!--b:" + strconv.Itoa(start) + "-" + strconv.Itoa(end)
		if id, has := ids[end]; has {
			marker += ":" + id
		} else if h := blockAnchorHash(src, starts, start, end); h != "" {
			marker += ":~" + h
		}
		marker += "-->"
		if _, err := io.WriteString(w, marker); err != nil {
			return err
		}
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

// blockMarkerRe — служебный комментарий renderBlocks. id либо настоящий
// block-id Obsidian (alnum/_-), либо хэш-якорь с ведущей «~».
var blockMarkerRe = regexp.MustCompile(`<!--b:(\d+)-(\d+)(?::([A-Za-z0-9_~-]+))?-->`)

// blockAnchorHash — content-addressed якорь блока. Текст нормализуется
// (любые пробелы → один пробел, обрезка по краям), чтобы переформатирование
// отступов не меняло ссылку. 10 hex-символов FNV-1a: ссылка короткая, а
// вероятность совпадения двух разных абзацев в одной заметке ничтожна.
func blockAnchorHash(src []byte, starts []int, start, end int) string {
	if start < 1 || end < start || start > len(starts) {
		return ""
	}
	from := starts[start-1]
	to := len(src)
	if end < len(starts) {
		to = starts[end]
	}
	if from > len(src) || to > len(src) || to <= from {
		return ""
	}
	text := strings.Join(strings.Fields(string(src[from:to])), " ")
	if text == "" {
		return ""
	}
	h := fnv.New64a()
	_, _ = io.WriteString(h, text)
	// Младшие 40 бит — ровно 10 hex-символов; ведущие нули сохраняем, чтобы
	// длина якоря не зависела от значения.
	s := strconv.FormatUint(h.Sum64()&0xFFFFFFFFFF, 16)
	for len(s) < 10 {
		s = "0" + s
	}
	return s
}

// applyBlockMarkers переносит данные маркера в атрибуты следующего тега и
// убирает сами комментарии.
func applyBlockMarkers(html string) string {
	var out strings.Builder
	last := 0
	for _, m := range blockMarkerRe.FindAllStringSubmatchIndex(html, -1) {
		if m[0] < last {
			continue
		}
		out.WriteString(html[last:m[0]])
		last = m[1]
		start := html[m[2]:m[3]]
		end := html[m[4]:m[5]]
		id := ""
		if m[6] >= 0 {
			id = html[m[6]:m[7]]
		}
		rest := html[last:]
		lt := strings.IndexByte(rest, '<')
		if lt < 0 {
			continue
		}
		// Блок, который рендерится в пустую строку (определение ссылки или
		// сноски), оставляет два маркера подряд. Второй — не «следующий тег»:
		// прикрепить атрибуты не к чему, а если принять его за тег, last уедет
		// за его начало и следующий срез пойдёт назад (паника slice bounds).
		if strings.HasPrefix(rest[lt:], "<!--b:") {
			continue
		}
		gt := strings.IndexByte(rest[lt:], '>')
		if gt < 0 {
			continue
		}
		attrs := ` data-line="` + start + `-` + end + `"`
		switch {
		case strings.HasPrefix(id, "~"):
			// Хэш-якорь: в файл не пишется, живёт только в этом HTML.
			attrs += ` data-anchor="^` + id + `"`
		case id != "":
			attrs += ` id="^` + id + `" data-block="^` + id + `"`
		}
		out.WriteString(rest[:lt+gt])
		out.WriteString(attrs)
		last += lt + gt
	}
	out.WriteString(html[last:])
	return out.String()
}

// lineStarts — смещения начала каждой строки исходника.
func lineStarts(src []byte) []int {
	out := []int{0}
	for i, b := range src {
		if b == '\n' && i+1 < len(src) {
			out = append(out, i+1)
		}
	}
	return out
}

// lineOf переводит байтовое смещение в номер строки (1-based).
func lineOf(starts []int, off int) int {
	lo, hi := 0, len(starts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if starts[mid] <= off {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo + 1
}

// nodeLines находит диапазон строк узла — включая контейнеры (список, цитата),
// у которых своих Lines() нет: тогда берём границы первого и последнего
// потомка с известными строками.
func nodeLines(n ast.Node, starts []int) (int, int, bool) {
	first := -1
	last := -1
	var walk func(ast.Node)
	walk = func(x ast.Node) {
		// Lines() у inline-узлов паникует («can not call with inline nodes»),
		// поэтому спрашиваем только блочные узлы.
		if x.Type() == ast.TypeBlock {
			if segs := x.Lines(); segs != nil && segs.Len() > 0 {
				for i := 0; i < segs.Len(); i++ {
					s := segs.At(i)
					a, b := lineOf(starts, s.Start), lineOf(starts, s.Stop)
					if b < a {
						b = a
					}
					if first < 0 || a < first {
						first = a
					}
					if b > last {
						last = b
					}
				}
			}
		}
		for c := x.FirstChild(); c != nil; c = c.NextSibling() {
			walk(c)
		}
	}
	walk(n)
	if first < 0 || last < 0 {
		return 0, 0, false
	}
	return first, last, true
}

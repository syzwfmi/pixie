package vault

// render.go — markdown → HTML с поправками под Obsidian.
//
// Goldmark даёт GFM (таблицы, зачёркивание, списки задач, автолинки), а всё
// «обсидиановское» добавляется здесь:
//
//	[[Заметка]]            ссылка на заметку, ищется по имени, а не по пути
//	[[Заметка|подпись]]    ссылка с подписью
//	[[Заметка#раздел]]     ссылка с якорем
//	![[картинка.png]]      встраивание файла из vault
//	![[картинка.png|300]]  картинка с шириной (300 или 300x200)
//	[текст](Заметка.md)    обычная markdown-ссылка на .md тоже ведёт в просмотр
//	==текст==              хайлайт → <mark>
//
// Всё это разворачивается до markdown, но только вне блоков кода: иначе
// пример синтаксиса в заметке превратился бы в живую ссылку.

import (
	"bytes"
	"fmt"
	"html"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

// Renderer превращает markdown в HTML, зная, из какой заметки идёт рендер.
type Renderer struct {
	Vault *Vault
	// Base — префикс URL, под которым смонтирован vault: "" для корня
	// (Funnel срезает /vault) или "/vault" при прямом доступе в LAN.
	Base string

	md goldmark.Markdown

	// Кэш на один рендер: индекс заметок и список файлов. Раньше каждая
	// вики-ссылка и каждое вложение заново обходили весь vault, и заметка со
	// ста ссылками открывалась секундами. Поля не синхронизированы, потому
	// что рендерер копируется на каждый запрос (см. handleNote).
	idx     map[string][]string
	files   []string
	filesOK bool
}

// index отдаёт индекс заметок, строя его не больше одного раза за рендер.
func (r *Renderer) index() map[string][]string {
	if r.idx == nil {
		if idx, err := r.Vault.Index(); err == nil {
			r.idx = idx
		} else {
			r.idx = map[string][]string{}
		}
	}
	return r.idx
}

// allFiles — список всех файлов vault, тоже один раз за рендер.
func (r *Renderer) allFiles() []string {
	if !r.filesOK {
		if files, err := r.Vault.walkFiles(); err == nil {
			r.files = files
		}
		r.filesOK = true
	}
	return r.files
}

// NewRenderer собирает рендерер. base нормализуется: "" или "/vault".
func NewRenderer(v *Vault, base string) *Renderer {
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	if base == "/" {
		base = ""
	}
	return &Renderer{
		Vault: v,
		Base:  base,
		md: goldmark.New(
			goldmark.WithExtensions(extension.GFM, extension.Footnote),
			goldmark.WithParserOptions(parser.WithAutoHeadingID()),
			goldmark.WithRendererOptions(gmhtml.WithHardWraps()),
		),
	}
}

// Markdown рендерит заметку from (путь относительно корня) в HTML фрагмент.
func (r *Renderer) Markdown(src, from string) (string, error) {
	return r.render(src, from, false)
}

// MarkdownAnnotated — то же, но с data-line у блоков и id у блоков с ^block-id:
// нужно странице заметки для ссылок на заголовок и абзац.
func (r *Renderer) MarkdownAnnotated(src, from string) (string, error) {
	return r.render(src, from, true)
}

func (r *Renderer) render(src, from string, annotate bool) (string, error) {
	expanded, math := extractMath(r.expandWiki(src, from))
	// Хайлайты вынимаем после формул, возвращаем после restoreMath —
	// тогда плейсхолдеры {{MATHn}} и {{HLn}} не пересекаются.
	expanded, hl := extractHighlights(expanded)
	// block-id снимаем с текста до парсинга, но запоминаем по номерам строк:
	// блоки получат data-line и, где надо, id="^id".
	expanded, blockIDs := stripBlockIDs(expanded)
	ids := newSlugIDs()
	doc := r.md.Parser().Parse(
		text.NewReader([]byte(expanded)),
		parser.WithContext(parser.NewContext(parser.WithIDs(ids))),
	)
	var buf bytes.Buffer
	if err := renderBlocks(r.md.Renderer(), &buf, []byte(expanded), doc, blockIDs, annotate); err != nil {
		return "", err
	}
	out := r.fixLinks(buf.String(), from)
	out = transformCallouts(out)
	out = restoreMath(out, math)
	out = restoreHighlights(out, hl, math)
	out = taskCheckboxes(out)
	if annotate {
		out = applyBlockMarkers(out)
	}
	return out, nil
}

var (
	// Goldmark ставит disabled="" у чекбокса задачи: без него галочку не
	// нажать. data-task — номер задачи в файле, по нему сервер находит строку.
	cbRe = regexp.MustCompile(`<input([^>]*?)type="checkbox"([^>]*)>`)
	// Внешние ссылки не должны уводить со страницы vault'а.
	extRe = regexp.MustCompile(`<a href="(https?://[^"]*)"`)
)

// taskCheckboxes делает чекбоксы задач кликабельными и нумерует их по порядку
// в заметке — так же, как их считает Vault.SetTask.
func taskCheckboxes(html string) string {
	n := 0
	out := cbRe.ReplaceAllStringFunc(html, func(m string) string {
		sub := cbRe.FindStringSubmatch(m)
		attrs := strings.Replace(sub[1], "disabled=\"\"", "", 1)
		attrs = strings.Replace(attrs, "disabled", "", 1)
		attrs = strings.TrimSpace(attrs)
		if attrs != "" {
			attrs += " "
		}
		tag := `<input ` + fmt.Sprintf(`data-task="%d" `, n) + attrs + `type="checkbox"` + sub[2] + `>`
		n++
		return tag
	})
	return extRe.ReplaceAllString(out, `<a href="$1" target="_blank" rel="noopener noreferrer"`)
}

// slugIDs — свои id для заголовков: стандартный goldmark выкидывает кириллицу,
// и якорь [[Заметка#Раздел]] в русской заметке не находился бы.
type slugIDs struct {
	used map[string]int
}

func newSlugIDs() parser.IDs { return &slugIDs{used: map[string]int{}} }

func (s *slugIDs) Generate(value []byte, kind ast.NodeKind) []byte {
	base := slug(string(value))
	if base == "" {
		base = "section"
	}
	id := base
	if n, ok := s.used[id]; ok {
		for {
			n++
			id = fmt.Sprintf("%s-%d", base, n)
			if _, busy := s.used[id]; !busy {
				break
			}
		}
		s.used[id] = n
	} else {
		s.used[id] = 0
	}
	return []byte(id)
}

func (s *slugIDs) Put(value []byte) {
	s.used[string(value)] = 0
}

var wikiRe = regexp.MustCompile(`!?\[\[([^\[\]\n]+)\]\]`)

var imageExt = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".svg": true, ".avif": true, ".bmp": true,
}

// expandWiki заменяет [[...]] на markdown-ссылки с внутренними схемами
// vaultlink:/vaultmiss:/vaultfile: — их разбирает fixLinks уже после рендера.
func (r *Renderer) expandWiki(src, from string) string {
	var b strings.Builder
	inFence := false
	fence := ""
	for _, line := range strings.SplitAfter(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			marker := trimmed[:3]
			switch {
			case !inFence:
				inFence, fence = true, marker
			case strings.HasPrefix(trimmed, fence):
				inFence, fence = false, ""
			}
			b.WriteString(line)
			continue
		}
		if inFence {
			b.WriteString(line)
			continue
		}
		b.WriteString(wikiRe.ReplaceAllStringFunc(line, func(m string) string {
			inner := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(m, "!"), "[["), "]]")
			target, label := inner, ""
			if i := strings.Index(inner, "|"); i >= 0 {
				target, label = strings.TrimSpace(inner[:i]), strings.TrimSpace(inner[i+1:])
			}
			anchor := ""
			if i := strings.IndexAny(target, "#^"); i >= 0 {
				a := strings.Trim(target[i:], "#^ ")
				if a != "" {
					anchor = "#" + slug(a)
				}
				target = strings.TrimSpace(target[:i])
			}
			if label == "" {
				label = target
			}
			// [[#Раздел]] — ссылка на раздел этой же заметки: цели нет, но
			// якорь есть, и ссылка должна отрендериться, а не остаться текстом.
			if target == "" {
				if anchor == "" {
					return m
				}
				if label == "" {
					label = strings.TrimPrefix(inner, "#")
				}
				return fmt.Sprintf("[%s](%s)", escapeLabel(label), anchor)
			}
			if ext := strings.ToLower(path.Ext(target)); imageExt[ext] {
				if p := r.findFile(target, from); p != "" {
					// «|300» / «|300x200» — размер картинки, а не подпись.
					// Raw HTML в markdown не проходит, поэтому размер
					// доставляется в готовом HTML: прячем его в alt, его
					// разберёт resizeImgs в fixLinks.
					if imgDimRe.MatchString(label) {
						label = "|" + label
					}
					return fmt.Sprintf("![%s](vaultfile:%s)", escapeLabel(label), escapePath(p))
				}
				return m
			}
			if p := r.Vault.resolve(target, from, r.index()); p != "" {
				return fmt.Sprintf("[%s](vaultlink:%s%s)", escapeLabel(label), escapePath(p), anchor)
			}
			// [[файл.pdf]] — в Obsidian это ссылка на вложение, а resolve()
			// ищет только заметки: без этой ветки существующий pdf выглядел
			// как «заметка не найдена», и открыть его из заметки было нельзя.
			if p := r.findFile(target, from); p != "" {
				return fmt.Sprintf("[%s](vaultattach:%s%s)", escapeLabel(label), escapePath(p), anchor)
			}
			return fmt.Sprintf("[%s](vaultmiss:%s)", escapeLabel(label), escapePath(target))
		}))
	}
	return b.String()
}

// findFile ищет файл вложения: рядом с заметкой, затем от корня, затем по имени.
func (r *Renderer) findFile(name, from string) string {
	name = strings.TrimPrefix(strings.ReplaceAll(name, "\\", "/"), "/")
	cands := []string{path.Join(path.Dir(from), name), name}
	for _, c := range cands {
		if clean, err := r.Vault.Clean(c); err == nil {
			if full, err := r.Vault.Abs(clean); err == nil {
				if st, err := os.Stat(full); err == nil && !st.IsDir() {
					return clean
				}
			}
		}
	}
	// Имя без пути: ищем по всему vault (вложения Obsidian часто лежат в одной папке).
	notes := r.allFiles()
	base := strings.ToLower(path.Base(name))
	for _, p := range notes {
		if strings.ToLower(path.Base(p)) == base {
			return p
		}
	}
	return ""
}

var (
	linkRe = regexp.MustCompile(`href="(vaultlink|vaultmiss|vaultattach):([^"]*)"`)
	fileRe = regexp.MustCompile(`src="(vaultfile):([^"]*)"`)
	mdRe   = regexp.MustCompile(`href="([^":#/][^":#]*\.md)(#[^"]*)?"`)
	// relLinkRe — относительные ссылки не на .md (pdf, zip, mp3…). Их надо
	// довести до /files/: модалка вложений ловит клик по href с /files/,
	// а /n/Звук/doc.pdf — это 404.
	relLinkRe = regexp.MustCompile(`href="([^":#/][^":#]*)(#[^"]*)?"`)
	relImgRe  = regexp.MustCompile(`src="([^":]+)"`)
	// imgTagRe — <img …> целиком в готовом HTML; атрибуты разбираем отдельно.
	imgTagRe = regexp.MustCompile(`<img[^>]*>`)
	// imgAltRe — значение alt: goldmark экранирует кавычки, поэтому внутри
	// значения нет сырой " и [^"]* безопасен.
	imgAltRe = regexp.MustCompile(`alt="([^"]*)"`)
)

// imgDimRe — «300» или «300x200»: размер картинки (Obsidian: ![[img|300]]).
var imgDimRe = regexp.MustCompile(`^(\d+)(?:x(\d+))?$`)

// resizeImgs разбирает у <img> alt вида «…|300» / «…|300x200» — размер из
// Obsidian-синтаксиса ![[картинка|300]] и markdown-формы ![alt|300](…),
// выставляет width/height и чистит alt. Хвост после последнего «|», не
// совпадающий с размером, — обычная подпись, её не трогаем.
func resizeImgs(h string) string {
	return imgTagRe.ReplaceAllStringFunc(h, func(tag string) string {
		alt := imgAltRe.FindStringSubmatch(tag)
		if alt == nil {
			return tag
		}
		i := strings.LastIndex(alt[1], "|")
		if i < 0 {
			return tag
		}
		dim := imgDimRe.FindStringSubmatch(alt[1][i+1:])
		if dim == nil {
			return tag
		}
		tag = strings.Replace(tag, alt[0], `alt="`+alt[1][:i]+`"`, 1)
		attrs := ` width="` + dim[1] + `"`
		if dim[2] != "" {
			attrs += ` height="` + dim[2] + `"`
		}
		return strings.TrimSuffix(tag, ">") + attrs + ">"
	})
}

// fixLinks приводит внутренние схемы к настоящим URL и чинит относительные
// ссылки: заметка живёт на /n/a/b.md, поэтому «рядом» — это /files/a/.
func (r *Renderer) fixLinks(out, from string) string {
	out = linkRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := linkRe.FindStringSubmatch(m)
		scheme, raw := sub[1], sub[2]
		val, err := url.PathUnescape(raw)
		if err != nil {
			val = raw
		}
		if scheme == "vaultmiss" {
			// val приходит из PathUnescape, то есть кавычки (%22) в нём снова
			// настоящие. Без экранирования они закрывают атрибут title и
			// превращаются в обработчик события: `[[x" onfocus="alert(1)//]]`.
			return fmt.Sprintf(`href="#" class="wl missing" title="заметка «%s» не найдена"`, html.EscapeString(val))
		}
		anchor := ""
		if i := strings.Index(val, "#"); i >= 0 {
			val, anchor = val[:i], val[i:]
		}
		// Вложение (pdf, zip, аудио): отдаём ссылку на /files/. Модалка
		// вложений на клиенте открывается по href, содержащему /files/.
		if scheme == "vaultattach" {
			return fmt.Sprintf(`href="%s%s" class="wl file"`, r.fileURL(val), anchor)
		}
		if strings.HasPrefix(val, "/") {
			return `href="#" class="wl missing"`
		}
		return fmt.Sprintf(`href="%s%s" class="wl"`, r.noteURL(val), anchor)
	})
	out = fileRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := fileRe.FindStringSubmatch(m)
		val, err := url.PathUnescape(sub[2])
		if err != nil {
			val = sub[2]
		}
		return fmt.Sprintf(`src="%s"`, r.fileURL(val))
	})
	// Обычные markdown-ссылки на .md: [x](Заметка.md) → просмотр заметки.
	out = mdRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := mdRe.FindStringSubmatch(m)
		raw, frag := sub[1], sub[2]
		val, err := url.PathUnescape(raw)
		if err != nil {
			val = raw
		}
		p := r.Vault.resolve(val, from, r.index())
		if p == "" {
			return m
		}
		return fmt.Sprintf(`href="%s%s"`, r.noteURL(p), frag)
	})
	// Относительные ссылки на вложения: [pdf](Звук/doc.pdf). Без переписывания
	// браузер уходит на /n/Звук/doc.pdf и получает 404, а модалка вложений
	// (и pdf.js) открываются только по href с /files/.
	out = relLinkRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := relLinkRe.FindStringSubmatch(m)
		raw, frag := sub[1], sub[2]
		val, err := url.PathUnescape(raw)
		if err != nil {
			val = raw
		}
		if strings.HasPrefix(val, "//") || strings.HasPrefix(val, "/") || strings.HasPrefix(val, "#") {
			return m
		}
		if p := r.findFile(val, from); p != "" {
			return fmt.Sprintf(`href="%s%s"`, r.fileURL(p), frag)
		}
		return m
	})
	// Относительные картинки/файлы: src="pic.png" (goldmark процент-кодирует
	// не-ASCII, поэтому сначала раскодируем).
	out = relImgRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := relImgRe.FindStringSubmatch(m)
		src := sub[1]
		if v, err := url.PathUnescape(src); err == nil {
			src = v
		}
		if strings.HasPrefix(src, "//") || strings.HasPrefix(src, "/") || strings.HasPrefix(src, "#") {
			return m
		}
		if strings.HasPrefix(src, "data:") {
			return m
		}
		if p := r.findFile(src, from); p != "" {
			return fmt.Sprintf(`src="%s"`, r.fileURL(p))
		}
		return m
	})
	// Размеры картинок — последним проходом, когда src уже переписан.
	return resizeImgs(out)
}

// noteURL — адрес просмотра заметки с учётом Base и сегментного экранирования.
func (r *Renderer) noteURL(rel string) string {
	return r.Base + "/n/" + escapePath(rel)
}

func (r *Renderer) fileURL(rel string) string {
	return r.Base + "/files/" + escapePath(rel)
}

// escapePath экранирует каждый сегмент, оставляя / разделителем.
func escapePath(rel string) string {
	rel = strings.TrimPrefix(strings.ReplaceAll(rel, "\\", "/"), "/")
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func escapeLabel(s string) string {
	return strings.NewReplacer("[", "\\[", "]", "\\]").Replace(s)
}

// ---------- формулы ($…$, $$…$$) ----------

// Формулы вынимаются из markdown до рендера и возвращаются после: иначе
// goldmark mangling'ом ломает TeX — _ превращает в <em>, | в таблицах режет
// ячейки, а { } в HTML-выводе лучше не трогать. Плейсхолдер — чистый текст,
// который markdown не изменяет; на клиенте его рисует KaTeX.
var (
	reDisplayMath = regexp.MustCompile(`\$\$([\s\S]+?)\$\$`)
	reInlineMath  = regexp.MustCompile(`\$([^$\n]+?)\$`)
	mathPhRe      = regexp.MustCompile(`\{\{MATH(\d+)\}\}`)
)

// extractMath заменяет формулы плейсхолдерами и возвращает их список.
// Внутри fence-блоков и строк с inline-кодом формулы не ищем: там $ — просто
// текст (иначе пример «цена $5, а $10» в коде превращался бы в формулу).
// Блочные $$…$$ ищем по всему сегменту вне fence сразу — они живут на
// нескольких строках; inline $…$ — построчно.
func extractMath(src string) (string, map[string]string) {
	math := map[string]string{}
	n := 0
	keep := func(tex string) string {
		id := n
		n++
		math["{{MATH"+strconv.Itoa(id)+"}}"] = tex
		return "{{MATH" + strconv.Itoa(id) + "}}"
	}
	process := func(chunk string) string {
		chunk = reDisplayMath.ReplaceAllStringFunc(chunk, func(m string) string {
			return keep(strings.TrimSpace(m[2 : len(m)-2]))
		})
		return reInlineMath.ReplaceAllStringFunc(chunk, func(m string) string {
			tex := m[1 : len(m)-1]
			// $…$ с пробелом у края — не формула: «стоимость $5 и $10 здесь».
			if strings.HasPrefix(tex, " ") || strings.HasSuffix(tex, " ") {
				return m
			}
			return keep(tex)
		})
	}
	var b strings.Builder
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			b.WriteString(process(plain.String()))
			plain.Reset()
		}
	}
	inFence := false
	fence := ""
	for _, line := range strings.SplitAfter(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			marker := trimmed[:3]
			switch {
			case !inFence:
				flush()
				inFence, fence = true, marker
			case strings.HasPrefix(trimmed, fence):
				inFence, fence = false, ""
			}
			b.WriteString(line)
			continue
		}
		if inFence || strings.Contains(line, "`") {
			// Содержимое fence и строки с inline-кодом не обрабатываем: $ там
			// обычный текст («цена $5» в примере кода не станет формулой).
			flush()
			b.WriteString(line)
			continue
		}
		plain.WriteString(line)
	}
	flush()
	return b.String(), math
}

// restoreMath ставит вынутые формулы обратно: одиночный плейсхолдер на
// абзац — блочной формулой, в строке — span.
func restoreMath(h string, math map[string]string) string {
	h = reMathPara.ReplaceAllStringFunc(h, func(m string) string {
		ph := m[3 : len(m)-4] // содержимое <p>…</p> без тегов
		tex, ok := math[ph]
		if !ok {
			return m
		}
		delete(math, ph)
		return `<div class="math display">` + html.EscapeString(tex) + `</div>`
	})
	return mathPhRe.ReplaceAllStringFunc(h, func(ph string) string {
		tex, ok := math[ph]
		if !ok {
			return ph
		}
		return `<span class="math">` + html.EscapeString(tex) + `</span>`
	})
}

var reMathPara = regexp.MustCompile(`(?s)<p>(\{\{MATH\d+\}\})</p>`)

// ---------- хайлайты ==текст== ----------

// Хайлайты — тот же плейсхолдерный механизм, что у формул: goldmark не знает
// ==…== (GFM их не поддерживает), и «=» остался бы простым текстом. Вынимаем
// после extractMath, возвращаем после restoreMath — чтобы плейсхолдеры
// {{MATHn}} и {{HLn}} не пересекались.
var (
	reHighlight = regexp.MustCompile(`==([^=\n]+)==`)
	hlPhRe      = regexp.MustCompile(`\{\{HL(\d+)\}\}`)
)

// hlEmoji — цветные кружки в начале хайлайта задают цвет подложки: сам эмодзи
// не рисуется, цвет уходит в --hl у <mark> (его подхватывает CSS в style.go).
// Кружки ⚪/⚫ в тексте обычно идут с variation selector U+FE0F — учитываем
// его при срезании, но в карте не храним.
var hlEmoji = map[string]string{
	"🟠": "#f2994a",
	"🔴": "#eb5757",
	"🟡": "#f2c94c",
	"🟢": "#27ae60",
	"🔵": "#2f80ed",
	"🟣": "#9b51e1",
	"🟤": "#8d6e63",
	"⚪": "#9aa5b8",
	"⚫": "#3a3f4a",
}

// hlEmojiColor отделяет от начала хайлайта цветной кружок: возвращает его цвет
// и остаток текста. Кружок может быть записан с U+FE0F после себя — тоже срезаем.
func hlEmojiColor(s string) (color, rest string, ok bool) {
	for e, c := range hlEmoji {
		if !strings.HasPrefix(s, e) {
			continue
		}
		rest = strings.TrimPrefix(s[len(e):], "\uFE0F")
		// Пробел после кружка — разделитель «🟠 важно», не часть текста.
		return c, strings.TrimLeft(rest, " "), true
	}
	return "", s, false
}

// extractHighlights заменяет ==текст== плейсхолдерами {{HLn}} и возвращает их
// список. Хайлайт живёт в пределах одной строки, поэтому достаточно
// построчного прохода; fence-блоки и строки с inline-кодом не трогаем —
// подход тот же, что в extractMath: там == обычный текст.
func extractHighlights(src string) (string, map[string]string) {
	hl := map[string]string{}
	n := 0
	keep := func(s string) string {
		id := n
		n++
		ph := "{{HL" + strconv.Itoa(id) + "}}"
		hl[ph] = s
		return ph
	}
	var b strings.Builder
	inFence := false
	fence := ""
	for _, line := range strings.SplitAfter(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			marker := trimmed[:3]
			switch {
			case !inFence:
				inFence, fence = true, marker
			case strings.HasPrefix(trimmed, fence):
				inFence, fence = false, ""
			}
			b.WriteString(line)
			continue
		}
		if inFence || strings.Contains(line, "`") {
			// Содержимое fence и строки с inline-кодом не обрабатываем:
			// == там обычный текст («сравнить a == b» в коде — не хайлайт).
			b.WriteString(line)
			continue
		}
		b.WriteString(reHighlight.ReplaceAllStringFunc(line, func(m string) string {
			return keep(m[2 : len(m)-2])
		}))
	}
	return b.String(), hl
}

// restoreHighlights ставит вынутые хайлайты обратно, экранируя содержимое —
// так же, как restoreMath экранирует TeX. Текст в плейсхолдере хранится сырым,
// поэтому цветной кружок в начале видно здесь: он превращается в цвет
// подложки (--hl), а не в текст. Формула внутри хайлайта: её плейсхолдер
// {{MATHn}} остался в сохранённом тексте (в HTML его при restoreMath уже не
// было) — восстанавливаем span'ом.
func restoreHighlights(h string, hl, math map[string]string) string {
	return hlPhRe.ReplaceAllStringFunc(h, func(ph string) string {
		s, ok := hl[ph]
		if !ok {
			return ph
		}
		open := `<mark>`
		if color, rest, has := hlEmojiColor(s); has {
			open = `<mark style="--hl:` + color + `">`
			s = rest
		}
		inner := html.EscapeString(s)
		inner = mathPhRe.ReplaceAllStringFunc(inner, func(mph string) string {
			if tex, ok := math[mph]; ok {
				return `<span class="math">` + html.EscapeString(tex) + `</span>`
			}
			return mph
		})
		return open + inner + `</mark>`
	})
}

// ---------- callouts Obsidian: > [!info] Заголовок ----------

// calloutHead — первая строка блока-цитаты: [!тип] с optional заголовком.
var calloutHead = regexp.MustCompile(`(?s)^\s*<p>\[!(\w+)\]([+-]?) *([^\n<]*)`)

// calloutIcons — миниатюрные SVG (stroke, 24×24). Держим их в Go: так CSS и
// JS остаются пустыми, а редкий тип просто получает иконку info.
var calloutIcons = map[string]string{
	"info":     `<circle cx="12" cy="12" r="9"/><path d="M12 8h.01M11 12h1v5h1"/>`,
	"note":     `<path d="M12 20h9M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/>`,
	"tip":      `<path d="M9 18h6M10 21h4M12 3a6 6 0 0 1 3.6 10.8c-.6.5-1 1.2-1.2 2H9.6c-.2-.8-.6-1.5-1.2-2A6 6 0 0 1 12 3Z"/>`,
	"success":  `<circle cx="12" cy="12" r="9"/><path d="m8.5 12 2.5 2.5 4.5-5"/>`,
	"question": `<circle cx="12" cy="12" r="9"/><path d="M9.3 9a2.8 2.8 0 1 1 4 2.5c-.8.4-1.3 1-1.3 1.9v.3M12 17h.01"/>`,
	"warning":  `<path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0ZM12 9v4M12 17h.01"/>`,
	"danger":   `<circle cx="12" cy="12" r="9"/><path d="m8 8 8 8M16 8l-8 8"/>`,
	"bug":      `<path d="m8 2 1.9 1.9M16 2l-1.9 1.9M9 7.5A3.5 3.5 0 0 1 15 7.5c1.5 1.2 2 2.9 2 4.5a7 7 0 0 1-2 5H9a7 7 0 0 1-2-5c0-1.6.5-3.3 2-4.5ZM3 12h4M17 12h4M5 5l3 3M19 5l-3 3M5 19l3-3M19 19l-3-3"/>`,
	"example":  `<path d="M4 6h16M4 12h10M4 18h14"/>`,
	"quote":    `<path d="M6 17c-2 0-3-1.5-3-3.4C3 10 5 7.6 8 6.5l.7 1.4C6.6 8.9 5.5 10 5.3 11.4c.2-.1.5-.1.7-.1 1.6 0 2.8 1.2 2.8 2.8S7.6 17 6 17Zm9 0c-2 0-3-1.5-3-3.4 0-3.6 2-6 5-7.1l.7 1.4c-2.1 1-3.2 2.1-3.4 3.5.2-.1.5-.1.7-.1 1.6 0 2.8 1.2 2.8 2.8S16.6 17 15 17Z"/>`,
	"abstract": `<rect x="4" y="3" width="16" height="18" rx="2"/><path d="M8 8h8M8 12h8M8 16h5"/>`,
	"todo":     `<circle cx="12" cy="12" r="9"/><path d="m8.5 12 2.5 2.5 4.5-5"/>`,
}

// calloutAlias сворачивает синонимы Obsidian к базовым типам.
var calloutAlias = map[string]string{
	"note": "note", "info": "info", "tip": "tip", "hint": "tip", "important": "tip",
	"success": "success", "check": "success", "done": "success",
	"question": "question", "help": "question", "faq": "question",
	"warning": "warning", "caution": "warning", "attention": "warning",
	"danger": "danger", "error": "danger", "failure": "danger", "missing": "danger",
	"bug": "bug", "example": "example", "quote": "quote", "cite": "quote",
	"abstract": "abstract", "summary": "abstract", "tldr": "abstract", "todo": "todo",
}

func calloutClass(kind string) string {
	base := calloutAlias[strings.ToLower(kind)]
	if base == "" {
		base = "note"
	}
	return "callout-" + base
}

func calloutTitleDefault(kind string) string {
	base := calloutAlias[strings.ToLower(kind)]
	if base == "" {
		base = "note"
	}
	// Пользовательский заголовок уже был в тексте; дефолт — как в Obsidian.
	switch base {
	case "info":
		return "Info"
	case "tip":
		return "Tip"
	case "success":
		return "Done"
	case "question":
		return "Question"
	case "warning":
		return "Warning"
	case "danger":
		return "Danger"
	case "abstract":
		return "Summary"
	default:
		return strings.ToUpper(base[:1]) + base[1:]
	}
}

func calloutIcon(kind string) string {
	base := calloutAlias[strings.ToLower(kind)]
	if base == "" {
		base = "info"
	}
	svg, ok := calloutIcons[base]
	if !ok {
		svg = calloutIcons["info"]
	}
	return `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">` + svg + `</svg>`
}

// calloutTailJunk — мусор в начале тела callout: остатки параграфа заголовка
// (<br> от hard-wrap, закрывающий </p>) и пустые строки вокруг них.
var calloutTailJunk = regexp.MustCompile(`^(?:\s|<br\s*/?>|</p>)+`)

// blockStartRe — хвост начинается с блочного элемента: значит это готовое
// тело callout и оборачивать его в <p> не нужно.
var blockStartRe = regexp.MustCompile(`^<(p|ul|ol|table|pre|h[1-6]|div|blockquote)[\s>]`)

// transformCallouts превращает цитаты, начинающиеся с [!тип], в div.callout.
// Вложенные цитаты внутри callout тоже обрабатываются: сканер считает
// глубину <blockquote>.
func transformCallouts(h string) string {
	var b strings.Builder
	for {
		i := strings.Index(h, "<blockquote>")
		if i < 0 {
			b.WriteString(h)
			return b.String()
		}
		depth, j, end := 0, 0, -1
		for j <= len(h[i:]) {
			switch {
			case strings.HasPrefix(h[i+j:], "<blockquote>"):
				depth++
				j += len("<blockquote>")
			case strings.HasPrefix(h[i+j:], "</blockquote>"):
				depth--
				j += len("</blockquote>")
				if depth == 0 {
					end = i + j
				}
			default:
				j++
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 { // незакрытая цитата — страхуемся, отдаём как есть
			b.WriteString(h)
			return b.String()
		}
		// Текст до цитаты (абзацы, заголовки между плашками) обязателен:
		// без него весь контент между callout выпадает из статьи.
		b.WriteString(h[:i])
		body := h[i+len("<blockquote>") : end-len("</blockquote>")]
		head := calloutHead.FindStringSubmatch(body)
		if head == nil {
			b.WriteString(h[i:end])
		} else {
			tail := body[calloutHead.FindStringIndex(body)[1]:]
			tail = strings.TrimPrefix(tail, "\n")
			title := strings.TrimSpace(head[3])
			title = strings.TrimRight(title, "-+ ")
			if title == "" {
				title = calloutTitleDefault(head[1])
			}
			// Фолдинг [!info]- пока не рисуем: раскрываем всегда.
			// Хвост начинается с остатка параграфа заголовка: при hard-wraps
			// это <br> и текст с висячим </p> (открывающий <p> съел регэксп
			// заголовка), при отдельном абзаце — закрывающий </p>. Мусор даёт
			// пустой пропуск под заголовком — выкидываем. Если после этого
			// остался не-блочный контент, оборачиваем в <p> — либо свой
			// закрывающий </p> уже в хвосте, либо добавляем свой.
			tail = calloutTailJunk.ReplaceAllString(tail, "")
			if tail != "" && !blockStartRe.MatchString(tail) {
				if strings.Contains(tail, "</p>") {
					tail = "<p>" + tail
				} else {
					tail = "<p>" + tail + "</p>"
				}
			}
			b.WriteString(`<div class="callout ` + calloutClass(head[1]) + `">` +
				`<div class="callout-title">` + calloutIcon(head[1]) + `<span>` + title + `</span></div>`)
			b.WriteString(tail)
			b.WriteString(`</div>`)
		}
		h = h[end:]
	}
}

// slug повторяет логику id заголовков: нижний регистр, буквы и цифры остаются
// (включая кириллицу), пробелы и дефисы — в один дефис, остальное выкидывается.
func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	dash := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r) || r == '-' || r == '_':
			dash = true
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		}
	}
	return b.String()
}

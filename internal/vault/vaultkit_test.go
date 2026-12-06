package vault

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// vaultkit_test.go — «исходник + правка → исходник» (п. 1.3 задания).
//
// Чистые функции клиента (assets/vaultkit.js: карта «видимый текст ↔
// исходник», точечная правка, разрез строки, построчное сравнение)
// прогоняются node-скриптом из testdata/vaultkit; сети не нужно. Node нужен
// только в тестах — для iOS-сборки он не нужен; если его нет, тест
// пропускается с явным сообщением.

func nodeBin(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node не найден: чистые функции vaultkit.js не проверены (нужен node в PATH)")
	}
	return p
}

// runVaultKit гоняет node-check.js на списке случаев и падает на ошибках.
func runVaultKit(t *testing.T, cases []map[string]any) {
	t.Helper()
	node := nodeBin(t)
	raw, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	caseFile := filepath.Join(dir, "cases.json")
	if err := os.WriteFile(caseFile, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	kitPath, err := filepath.Abs(filepath.Join("assets", "vaultkit.js"))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join("testdata", "vaultkit", "node-check.js")
	out, err := exec.Command(node, script, kitPath, caseFile).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var res struct {
		Results []struct {
			Name  string `json:"name"`
			OK    bool   `json:"ok"`
			Got   any    `json:"got"`
			Want  any    `json:"want"`
			Error string `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("ответ node не JSON: %v\n%s", err, out)
	}
	if len(res.Results) != len(cases) {
		t.Fatalf("ответов %d, случаев %d", len(res.Results), len(cases))
	}
	for i, r := range res.Results {
		if !r.OK {
			t.Errorf("случай %q (#%d):\n  got  = %v\n  want = %v\n  err  = %s\n  case = %v",
				r.Name, i, r.Got, r.Want, r.Error, cases[i])
		}
	}
}

// visiblePrefix — сколько видимых символов в исходной строке стоит до
// первого вхождения word. Берётся видимый текст строки (stripMarkup) и
// позиция слова в нём — ровно то, что получает курсор в отрисованном блоке.
func visiblePrefix(t *testing.T, line, word string) int {
	t.Helper()
	vis := stripMarkup(line)
	for i := 0; i+len(word) <= len(vis); i++ {
		if vis[i:i+len(word)] == word {
			return i
		}
	}
	t.Fatalf("в видимом тексте %q нет %q", vis, word)
	return 0
}

// firstLine — абзац до первого перевода строки.
func firstLine(note string) string {
	for i := 0; i < len(note); i++ {
		if note[i] == '\n' {
			return note[:i]
		}
	}
	return note
}

// replaceCase — «замена видимого слова в первом абзаце».
// Позицию слова находим в cm.plain (там маркеры уже на месте), меняем
// cm.plain → cm.plain и проверяем, что в файле поменялось только слово.
func replaceCase(t *testing.T, name, note, word, text, want string) map[string]any {
	// Проверяем, что слово вообще есть в видимом тексте (смысл теста).
	visiblePrefix(t, firstLine(note), word)
	script := "var i = cm.plain.indexOf(" + jsString(word) + ");\n" +
		"if (i < 0) throw new Error('нет слова: ' + " + jsString(word) + ");\n" +
		"var next = cm.plain.slice(0, i) + " + jsString(text) + " + cm.plain.slice(i + " + fmtInt(len([]rune(word))) + ");\n" +
		"return kit.applyEdit(NOTE, kit.editRange(cm, cm.plain, next));"
	return map[string]any{
		"name":   name,
		"note":   note,
		"map":    map[string]any{"start": 1, "end": 1},
		"script": script,
		"want":   want,
	}
}

// visToPlainJS — видимый индекс в тексте без разметки → тот же символ в
// cm.plain (маркеры там прозрачны: индексы считаются без них).
const visToPlainJS = "function visToPlain(plain, at) {\n" +
	"  if (at <= 0) return 0;\n" +
	"  var seen = 0, i = 0;\n" +
	"  var marks = {'*': 1, '`': 1, '~': 1, '=': 1};\n" +
	"  while (i < plain.length) {\n" +
	"    if (marks[plain.charAt(i)]) { i++; continue; }\n" +
	"    if (seen === at) return i;\n" +
	"    seen++; i++;\n" +
	"  }\n" +
	"  return plain.length;\n" +
	"}"

// fmtInt — int → строка (для вставки в JS-код).
func fmtInt(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		return "-" + string(b)
	}
	return string(b)
}

// jsString — строка → JS-литерал в одинарных кавычках с экранированием.
func jsString(s string) string {
	var b []byte
	b = append(b, '\'')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			b = append(b, '\\', '\\')
		case '\'':
			b = append(b, '\\', '\'')
		case '\n':
			b = append(b, '\\', 'n')
		case '\r':
			b = append(b, '\\', 'r')
		default:
			b = append(b, c)
		}
	}
	b = append(b, '\'')
	return string(b)
}

// stripMarkup — видимый текст строки (подмножество как в inlineParse).
func stripMarkup(s string) string {
	find := func(from int, to string) int {
		for k := from; k+len(to) <= len(s); k++ {
			if s[k:k+len(to)] == to {
				return k
			}
		}
		return -1
	}
	var vis []byte
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			vis = append(vis, s[i+1])
			i += 2
		case c == '`':
			j := find(i+1, "`")
			if j < 0 {
				vis = append(vis, s[i:]...)
				return string(vis)
			}
			vis = append(vis, s[i+1:j]...)
			i = j + 1
		case c == '=' && i+1 < len(s) && s[i+1] == '=':
			j := find(i+2, "==")
			if j < 0 {
				vis = append(vis, s[i:]...)
				return string(vis)
			}
			vis = append(vis, s[i+2:j]...)
			i = j + 2
		case c == '[' && i+1 < len(s) && s[i+1] == '[':
			j := find(i+2, "]]")
			if j < 0 {
				vis = append(vis, s[i:]...)
				return string(vis)
			}
			body := s[i+2 : j]
			for k := 0; k < len(body); k++ {
				if body[k] == '|' {
					body = body[k+1:]
					break
				}
			}
			vis = append(vis, body...)
			i = j + 2
		case c == '[':
			close := find(i+1, "]")
			if close < 0 || close+1 >= len(s) || s[close+1] != '(' {
				vis = append(vis, c)
				i++
				continue
			}
			vis = append(vis, stripMarkup(s[i+1:close])...)
			depth := 0
			k := close + 1
			for ; k < len(s); k++ {
				if s[k] == '(' {
					depth++
				} else if s[k] == ')' {
					depth--
					if depth == 0 {
						break
					}
				}
			}
			i = k + 1
		case (c == '*' || c == '_' || c == '~') && i+1 < len(s) && s[i+1] == c:
			j := find(i+2, string([]byte{c, c}))
			if j < 0 {
				vis = append(vis, s[i:]...)
				return string(vis)
			}
			vis = append(vis, stripMarkup(s[i+2:j])...)
			i = j + 2
		default:
			vis = append(vis, c)
			i++
		}
	}
	return string(vis)
}

// TestReverseEdit — замена слова в абзаце с разметкой меняет в файле
// только это слово; остальная разметка — байт-в-байт.
func TestReverseEdit(t *testing.T) {
	runVaultKit(t, []map[string]any{
		replaceCase(t, "жирный", "Абзац с **жирным** словом.", "словом", "слове", "Абзац с **жирным** слове."),
		replaceCase(t, "курсив", "Абзац с *наклонным* текстом.", "текстом", "тексту", "Абзац с *наклонным* тексту."),
		replaceCase(t, "зачёркнутый", "Абзац со ~~старым~~ текстом.", "текстом", "тексту", "Абзац со ~~старым~~ тексту."),
		replaceCase(t, "код", "Код `x := 1` и текст.", "текст", "текст2", "Код `x := 1` и текст2."),
		replaceCase(t, "ссылка", "Ссылка [на заметку](other.md) тут.", "тут", "здесь", "Ссылка [на заметку](other.md) здесь."),
		replaceCase(t, "вики", "Ссылка [[Заметка|любая]] тут.", "тут", "здесь", "Ссылка [[Заметка|любая]] здесь."),
		replaceCase(t, "выделение", "==жёлтое== слово тут.", "слово", "словом", "==жёлтое== словом тут."),
		replaceCase(t, "выделение с цветом", "==🔴 красное== слово.", "слово", "словом", "==🔴 красное== словом."),
		replaceCase(t, "экранирование", "Звёздочка \\* и слово.", "слово", "словом", "Звёздочка \\* и словом."),
		replaceCase(t, "метка ^id", "Абзац со словом ^abc.", "словом", "слове", "Абзац со слове ^abc."),
		replaceCase(t, "относительный адрес", "Адрес [файл](img/картинка.png) тут.", "тут", "здесь", "Адрес [файл](img/картинка.png) здесь."),
		replaceCase(t, "жирный в начале", "**Первое** слово тут.", "тут", "здесь", "**Первое** слово здесь."),
		replaceCase(t, "несколько тегов", "**Жирный** и `код` и [ссылка](a/b.md) хвост.", "хвост", "конец", "**Жирный** и `код` и [ссылка](a/b.md) конец."),
	})
}

// TestReverseEditNoChange — правка, которая ничего не меняет, возвращает
// исходник байт-в-байт.
func TestReverseEditNoChange(t *testing.T) {
	runVaultKit(t, []map[string]any{
		{
			"name":   "без изменений",
			"note":   "Строка с **жирным** и *курсивом*.",
			"map":    map[string]any{"start": 1, "end": 1},
			"script": "var same = kit.editRange(cm, cm.plain, cm.plain);\nreturn { same: same, src: kit.applyEdit(NOTE, same) };",
			"want":   map[string]any{"same": nil, "src": "Строка с **жирным** и *курсивом*."},
		},
	})
}

// TestLineOfCaret — строка с кареткой: маркеры показываются у неё, соседние
// строки остаются отрисованными. Скрипт возвращает pretty-строку, чтобы
// отчёт при падении читался.
func TestLineOfCaret(t *testing.T) {
	runVaultKit(t, []map[string]any{
		{
			"name":   "список, каретка во второй строке",
			"note":   "- пункт **жирный**\n- второй пункт\n\nАбзац.",
			"map":    map[string]any{"start": 1, "end": 2, "caret": 1, "kind": "LI"},
			"script": "var show = [];\nfor (var i = 0; i < cm.opens.length; i++) { if (cm.opens[i].length) show.push('open:' + i + ':' + cm.opens[i].join('')); }\nfor (var j = 0; j < cm.closes.length; j++) { if (cm.closes[j].length) show.push('close:' + j + ':' + cm.closes[j].join('')); }\nreturn { plain: cm.plain, tags: show };",
			"want": map[string]any{
				"plain": "пункт жирный\nвторой пункт",
				// У первой строки — маркер списка (тег) и закрытая звёздочная
				// пара; у строки каретки — маркер и закрывающая разметка.
				"tags": []any{"close:0:- - ", "close:1:- "},
			},
		},
	})
}

// TestSplitLine — разрез строки по каретке и граница внутри тега.
func TestSplitLine(t *testing.T) {
	runVaultKit(t, []map[string]any{
		{
			"name":   "граница внутри тега",
			"func":   "boundary",
			"args":   []any{[]any{map[string]any{"text": "жирное"}, map[string]any{"text": " слово"}}, 3},
			"want":   6,
		},
		{
			"name": "разрез строки",
			"func": "splitLine",
			"args": []any{"  abc def  ", 5},
			"want": map[string]any{"left": "  abc", "right": "def  "},
		},
	})
}

// TestDiffLines — построчное сравнение: типы строк и счётчики.
// diffLines возвращает массив с полями added/deleted; в JSON они попадают
// как свойства, поэтому проверяем через script.
func TestDiffLines(t *testing.T) {
	runVaultKit(t, []map[string]any{
		{
			"name":   "добавление",
			"script": "var d = kit.diffLines('a\\nb\\nc', 'a\\nb\\nc\\nd');\nreturn { added: d.added, deleted: d.deleted, types: d.map(function (x) { return x.type; }) };",
			"want":   map[string]any{"added": 1, "deleted": 0, "types": []string{"same", "same", "same", "add"}},
		},
	})
}

// TestDiffCounts — у простого построчного сравнения (общее начало/конец)
// замена строки в середине даёт: 3 удалённых и 4 добавленных, после
// общего «a»; это свойство алгоритма, а не ошибка.
func TestDiffCounts(t *testing.T) {
	runVaultKit(t, []map[string]any{
		{
			"name":   "счётчики",
			"script": "var d = kit.diffLines('a\\nb\\nc\\nd', 'a\\nB\\nc\\nd\\ne');\nreturn { added: d.added, deleted: d.deleted, types: d.map(function (x) { return x.type; }) };",
			"want":   map[string]any{"added": 4, "deleted": 3, "types": []string{"same", "del", "del", "del", "add", "add", "add", "add"}},
		},
	})
}

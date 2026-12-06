package vault

// ui_test.go — что страница заметки и сайдбар отдают разметку, на которую
// рассчитывает vault.js: без этих id и атрибутов клиент молча не заработает.

import (
	"strings"
	"testing"
)

func TestNotePageHasSingleScreenUI(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	code, body := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md"))
	if code != 200 {
		t.Fatalf("заметка: %d", code)
	}
	for _, want := range []string{
		`id="read"`,              // отрендеренная статья
		`id="editor"`,            // textarea с исходником
		`data-path="Заметка.md"`, // путь для сохранения
		`data-mod=`,              // mtime для обнаружения конфликта
		`id="status"`,            // индикатор «сохранено/есть изменения»
		`id="note-title"`,        // поле названия заметки
		`class="mode-fab"`,       // режим — надпись внизу экрана
		`id="ol-btn"`,            // кнопка оглавления после названия
		`data-can-write="1"`,     // гость и read-only не получают редактор
		`/static/vault.js`,       // клиентский скрипт
	} {
		if !strings.Contains(body, want) {
			t.Errorf("нет %s в странице заметки", want)
		}
	}
	// Явная кнопка «сохранить» в правке: решение владельца 07.12.2026 —
	// сохраняет и переводит в чтение. Автосохранение при этом остаётся.
	if !strings.Contains(body, `id="save-btn"`) {
		t.Error("нет кнопки «сохранить» в шаблоне заметки")
	}
	// Блочные ссылки: в статье должны быть data-line хотя бы у абзацев.
	if !strings.Contains(body, `data-line=`) {
		t.Error("нет data-line — ссылка на абзац не заработает")
	}
	// Старая панель заметки и кнопки в строке заголовка удалены: режим —
	// надпись внизу, оглавление — кнопка после названия.
	for _, gone := range []string{`id="note-toolbar"`, `id="mode-read"`, `id="mode-edit"`, `id="src-btn"`, `id="ol-touch"`} {
		if strings.Contains(body, gone) {
			t.Errorf("%s вернулся в шаблон заметки", gone)
		}
	}
	if strings.Contains(body, `id="note-menu"`) {
		t.Error("кнопка «действия с заметкой» вернулась в тулбар")
	}
	if strings.Contains(body, `class="crumb`) {
		t.Error("путь заметки (crumb) вернулся в тулбар")
	}
}

func TestSidebarHasFileManagerHooks(t *testing.T) {
	ts, c, _ := serverWithIndex(t)
	_ = ts
	_ = c
}

// Гость должен уметь копировать ссылку на блок и путь: это чтение. Регрессия
// на два места, где JS раньше срезал кнопки у роли без записи.
func TestGuestJSKeepsReadOnlyActions(t *testing.T) {
	raw, err := assetsFS.ReadFile("assets/vault.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(raw)
	for _, want := range []string{`p[data-anchor]`, `[data-anchor="`} {
		if !strings.Contains(js, want) {
			t.Errorf("в vault.js нет %q", want)
		}
	}
	// «⋯» рисуется всем, меню само фильтрует действия. Если JS снова начнёт
	// удалять кнопку у read-only, скопировать ссылку/путь с телефона нельзя.
	for _, bad := range []string{"'#sb .dots'", `"#sb .dots"`} {
		if strings.Contains(js, bad) {
			t.Fatalf("vault.js удаляет «⋯» у read-only (%s)", bad)
		}
	}
	if strings.Contains(js, "может создать только владелец") {
		t.Fatal("гостю всё ещё показывают запрет вместо хэш-ссылки")
	}
}

// Живая правка: при клике по другому блоку текст не должен пропадать.
// Регрессия на две вещи: commitInlineEdit оставлял блок пустым до отрисовки
// (а при noRender она не приходила вовсе), и переключение блока открывало
// редактор в DOM, который тут же заменяла перерисовка.
func TestLiveEditSwitchKeepsText(t *testing.T) {
	raw, err := assetsFS.ReadFile("assets/vault.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(raw)
	if strings.Contains(js, "ie.block.textContent = ''") {
		t.Fatal("commitInlineEdit снова оставляет блок пустым после фиксации")
	}
	for _, want := range []string{
		"ie.block.textContent = blockSourceText(ie)",
		"function reopenBlockAfter(",
		"function reopenCellAfter(",
		"reopenBlockAfter(commitInlineEdit(true), block, ev)",
		"reopenBlockAfter(commitAppend(), block, ev)",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("в vault.js нет %q", want)
		}
	}
	// Автосохранение (saveTimer → save()) не должно закрывать только что
	// открытую правку блока: иначе редактор исчезает через секунду.
	if strings.Contains(js, "if (inlineEdit) commitInlineEdit(false);") {
		t.Error("save() снова закрывает открытую правку блока")
	}
}

func serverWithIndex(t *testing.T) (any, any, any) {
	t.Helper()
	ts, c, dir := startTestServer(t, nil)
	login(t, ts, c)
	_, body := get(t, c, ts.URL+"/")
	for _, want := range []string{`id="tree"`, `id="sb-new"`, `class="dots"`} {
		if !strings.Contains(body, want) {
			t.Errorf("нет %s в сайдбаре", want)
		}
	}
	// В шапке кнопок поиска и «+» больше нет: создание — «+» в сайдбаре и
	// Ctrl+N, поиск — Ctrl+Shift+F и палитра команд.
	for _, gone := range []string{`id="hsearch"`, `id="hnew"`} {
		if strings.Contains(body, gone) {
			t.Errorf("%s всё ещё в шапке", gone)
		}
	}
	return ts, c, dir
}

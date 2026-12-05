package vault

// guest_test.go — гостевой вход: читать можно, писать нельзя. Проверяем не
// кнопки в HTML, а сервер: даже прямой POST с гостевой cookie должен получить
// 403, иначе «только чтение» — это косметика.

import (
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestGuestCanReadAndCannotWrite(t *testing.T) {
	ts, c, dir := startTestServer(t, func(cfg *Config) { cfg.Guest = true })

	// Вход без пароля.
	resp, err := c.PostForm(ts.URL+"/guest", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("вход гостем: код %d", resp.StatusCode)
	}

	code, body := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md"))
	if code != 200 || !strings.Contains(body, "См.") {
		t.Fatalf("гость не видит заметку: %d", code)
	}
	if !strings.Contains(body, `data-guest="1"`) || !strings.Contains(body, "гость") {
		t.Fatal("в странице нет пометки гостя")
	}
	if strings.Contains(body, ">править<") || strings.Contains(body, `href="/new"`) {
		t.Fatal("гостю показали кнопки правки/создания")
	}
	// Название у гостя — обычный текст, не поле: нет каретки, фокуса и
	// вызова клавиатуры, и нет надписи режима (переключать нечего).
	if strings.Contains(body, `<input id="note-title"`) {
		t.Fatal("гостю отдали поле названия заметки")
	}
	if !strings.Contains(body, `<h1 class="note-title"`) {
		t.Fatal("у гостя название не стало обычным текстом")
	}
	if strings.Contains(body, `class="mode-fab"`) {
		t.Fatal("гостю показали кнопку режима")
	}

	// Чтение файлов и ассетов разрешено.
	writeFile(t, dir, "Проекты/схема.pdf", "%PDF-1.4\n")
	if code, _ := get(t, c, ts.URL+"/files/"+escapePath("Проекты/схема.pdf")); code != 200 {
		t.Fatalf("гость не получил файл: %d", code)
	}
	if code, _ := get(t, c, ts.URL+"/static/pdf.min.js"); code != 200 {
		t.Fatalf("гость не получил ассет: %d", code)
	}

	// Ссылку на абзац гость копирует из уже отрендеренного HTML: настоящий
	// ^block-id дописать в файл он не может, поэтому сервер отдаёт
	// content-addressed якорь.
	_, body = get(t, c, ts.URL+"/n/"+escapePath("Заметка.md"))
	if !regexp.MustCompile(`data-anchor="\^~[0-9a-f]{10}"`).MatchString(body) {
		t.Fatal("гостю не отдали хэш-якорь абзаца")
	}
	if strings.Contains(body, `data-block="^~`) {
		t.Fatal("хэш-якорь попал в data-block")
	}
	// «⋯» у гостя открывает меню только для чтения (открыть/скопировать
	// ссылку/путь): без кнопки эти действия недоступны на телефоне.
	if !strings.Contains(body, `class="dots"`) {
		t.Fatal("у гостя нет кнопки «⋯» в дереве")
	}

	// Любая запись — 403, а не «страница логина» и не редирект.
	if code, _ := postForm(t, c, ts.URL+"/save", url.Values{"path": {"Заметка.md"}, "content": {"взлом"}}); code != http.StatusForbidden {
		t.Fatalf("гость сохранил заметку: код %d", code)
	}
	if code, _ := get(t, c, ts.URL+"/e/"+escapePath("Заметка.md")); code != http.StatusForbidden {
		t.Fatalf("гость открыл редактор: код %d", code)
	}
	if code, _ := get(t, c, ts.URL+"/new"); code != http.StatusForbidden {
		t.Fatalf("гость открыл создание: код %d", code)
	}
	if code, _ := postForm(t, c, ts.URL+"/new", url.Values{"path": {"взлом.md"}}); code != http.StatusForbidden {
		t.Fatalf("гость создал заметку: код %d", code)
	}
	if code, _ := postForm(t, c, ts.URL+"/api/task", url.Values{"path": {"Заметка.md"}, "n": {"0"}, "checked": {"1"}}); code != http.StatusForbidden {
		t.Fatalf("гость переключил задачу: код %d", code)
	}
	// POST /api/blocklink — это запись ^id в .md, а не чтение: гость получает
	// 403, иначе «скопировать ссылку» стало бы дырой в режиме только чтения.
	if code, _ := postAPI(t, c, ts.URL+"/api/blocklink", map[string]any{
		"path": "Заметка.md", "start": 3, "end": 3,
	}); code != http.StatusForbidden {
		t.Fatalf("гость создал block-id: код %d", code)
	}
}

func TestGuestDisabledByDefault(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	resp, err := c.PostForm(ts.URL+"/guest", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("гостевой вход выключен, а код %d", resp.StatusCode)
	}
	_, body := get(t, c, ts.URL+"/login")
	if strings.Contains(body, "войти как гость") {
		t.Fatal("кнопка гостя есть, хотя вход выключен")
	}
}

func TestLoginPageHasGuestButton(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })
	_, body := get(t, c, ts.URL+"/login")
	if !strings.Contains(body, "войти как гость") {
		t.Fatal("нет кнопки гостевого входа")
	}
}

func TestGuestCookieIsSigned(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })

	resp, err := c.PostForm(ts.URL+"/guest", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	base, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	var val string
	for _, ck := range c.Jar.Cookies(base) {
		if ck.Name == authCookieName {
			val = ck.Value
		}
	}
	if val == "" {
		t.Fatal("cookie гостя не выставлена")
	}

	// Подделанная подпись не должна открывать заметку: увидим только форму входа.
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/n/"+escapePath("Заметка.md"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: val + "x"})
	evil := &http.Client{}
	r2, err := evil.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Body.Close()
	b, _ := io.ReadAll(r2.Body)
	if strings.Contains(string(b), "См.") {
		t.Fatal("подделанная cookie дала доступ к заметке")
	}
}

// Отдельная проверка, что гостю достаётся именно его роль, а не владелец.
func TestGuestTokenRole(t *testing.T) {
	a, err := NewAuth("vault", testHash(t), "s3cret", 0)
	if err != nil {
		t.Fatal(err)
	}
	a.Guest = true
	now := time.Unix(1_800_000_000, 0)
	if role, ok := a.Valid(a.Token(now), now); !ok || role != RoleOwner {
		t.Fatalf("владелец: role=%v ok=%v", role, ok)
	}
	if role, ok := a.Valid(a.GuestToken(now), now); !ok || role != RoleGuest {
		t.Fatalf("гость: role=%v ok=%v", role, ok)
	}
	a.Guest = false
	if _, ok := a.Valid(a.GuestToken(now), now); ok {
		t.Fatal("гостевая cookie принята при выключенном входе")
	}
	if a.GuestToken(now) != "" {
		t.Fatal("GuestToken выдал токен при выключенном входе")
	}
}

func testHash(t *testing.T) string {
	t.Helper()
	h, err := HashPassword("пароль-для-теста")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

package vault

// theme_test.go — темы оформления: выбор привязан к аккаунту, переживает
// рестарт (файл рядом с конфигом), не течёт между владельцем и гостем.

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// themeTestServer — сервер с тем же гостём и файлом тем во временной папке.
func themeTestServer(t *testing.T) (*httptest.Server, *http.Client, string) {
	t.Helper()
	themeFile := filepath.Join(t.TempDir(), "vault-themes.json")
	ts, c, _ := startTestServer(t, func(cfg *Config) {
		cfg.Guest = true
		cfg.ThemeFile = themeFile
	})
	return ts, c, themeFile
}

func jarClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func TestThemeStorePersistsAndValidates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "themes.json")

	t1, err := loadThemes(path)
	if err != nil {
		t.Fatalf("пустой файл: %v", err)
	}
	if got := t1.get("vault"); got != themeDefault {
		t.Fatalf("дефолт = %q", got)
	}
	if err := t1.set("vault", ThemeAMOLED); err != nil {
		t.Fatal(err)
	}
	if err := t1.set("editor", ThemeLight); err != nil {
		t.Fatal(err)
	}
	if err := t1.set("vault", "нечто"); err == nil {
		t.Fatal("неизвестная тема принята")
	}

	// Новый экземпляр читает то же самое — это и есть «переживает рестарт».
	t2, err := loadThemes(path)
	if err != nil {
		t.Fatalf("чтение после записи: %v", err)
	}
	if got := t2.get("vault"); got != ThemeAMOLED {
		t.Fatalf("после перезагрузки = %q, ждали amoled", got)
	}
	if got := t2.get("editor"); got != ThemeLight {
		t.Fatalf("тема редактора = %q", got)
	}
	if got := t2.get("никого"); got != themeDefault {
		t.Fatalf("неизвестный аккаунт = %q", got)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"vault": "amoled"`) {
		t.Fatalf("файл тем: %s", raw)
	}

	// Битая запись не должна ронять загрузку: темы просто откатываются.
	if err := os.WriteFile(path, []byte("{битый"), 0o600); err != nil {
		t.Fatal(err)
	}
	t3, err := loadThemes(path)
	if err == nil {
		t.Fatal("битый JSON прочитан без ошибки")
	}
	if got := t3.get("vault"); got != themeDefault {
		t.Fatalf("после битого файла = %q", got)
	}

	// Старый ключ гостя из файла отбрасывается: гость теперь только cookie.
	if err := os.WriteFile(path, []byte(`{"guest":"amoled","vault":"light"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t4, err := loadThemes(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := t4.m[guestName]; ok {
		t.Fatal("ключ гостя загружен из файла — он должен игнорироваться")
	}
	if got := t4.get("vault"); got != ThemeLight {
		t.Fatalf("тема владельца рядом с гостем = %q", got)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), guestName) {
		t.Fatalf("гостевой ключ остался в файле: %s", raw)
	}
}

func TestThemePerAccountAndAsyncSave(t *testing.T) {
	ts, c, themeFile := themeTestServer(t)
	login(t, ts, c)

	code, body := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md"))
	if code != 200 || !strings.Contains(body, `data-theme="deepseek"`) {
		t.Fatalf("дефолтная тема: %d, data-theme есть: %v", code, strings.Contains(body, "data-theme="))
	}
	if !strings.Contains(body, `id="theme-btn"`) || !strings.Contains(body, `id="theme-menu"`) {
		t.Fatal("в шапке нет кнопки/меню темы")
	}

	resp, err := c.PostForm(ts.URL+"/theme", url.Values{"theme": {ThemeAMOLED}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /theme: %d, ждали 303", resp.StatusCode)
	}
	_, body = get(t, c, ts.URL+"/n/"+escapePath("Заметка.md"))
	if !strings.Contains(body, `data-theme="amoled"`) || !strings.Contains(body, `content="#000000"`) {
		t.Fatalf("amoled не применилась:\n%s", headOf(body, 400))
	}

	// Асинхронный запрос из vault.js: 204 без редиректа.
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/theme",
		strings.NewReader(url.Values{"theme": {ThemeLight}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Pixie-Async", "1")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("async POST /theme: %d, ждали 204", resp.StatusCode)
	}
	if _, body = get(t, c, ts.URL+"/"); !strings.Contains(body, `data-theme="light"`) {
		t.Fatal("light не применилась")
	}

	// Файл на диске: тема владельца сохранена.
	raw, err := os.ReadFile(themeFile)
	if err != nil {
		t.Fatalf("файл тем: %v", err)
	}
	if !strings.Contains(string(raw), `"u": "light"`) {
		t.Fatalf("в файле нет темы владельца: %s", raw)
	}

	// Перезапуск (новый сервер с тем же файлом) видит ту же тему.
	ts2, c2, _ := startTestServer(t, func(cfg *Config) {
		cfg.Guest = true
		cfg.ThemeFile = themeFile
	})
	login(t, ts2, c2)
	if _, body := get(t, c2, ts2.URL+"/"); !strings.Contains(body, `data-theme="light"`) {
		t.Fatal("после перезапуска тема не восстановилась")
	}
}

// Каждая тема из themeDefs должна быть в меню: список рендерится из того же
// слайса, но подпись/значение легко потерять при правке шаблона.
func TestThemeMenuListsEveryTheme(t *testing.T) {
	ts, c, _ := themeTestServer(t)
	login(t, ts, c)
	_, body := get(t, c, ts.URL+"/")
	if n := strings.Count(body, "data-theme-opt="); n != len(themeDefs) {
		t.Fatalf("в меню %d тем, в themeDefs %d", n, len(themeDefs))
	}
	for _, d := range themeDefs {
		if !strings.Contains(body, `value="`+d.ID+`"`) {
			t.Errorf("темы %s нет в меню", d.ID)
		}
		if !strings.Contains(body, ">"+d.Label+"</button>") {
			t.Errorf("у темы %s нет подписи %q", d.ID, d.Label)
		}
		if !strings.Contains(body, `data-theme-color="`+d.Color+`"`) {
			t.Errorf("у темы %s нет цвета строки статуса", d.ID)
		}
	}
}

func TestThemeIsolatedBetweenAccounts(t *testing.T) {
	ts, c, themeFile := themeTestServer(t)
	login(t, ts, c)
	if code, _ := postForm(t, c, ts.URL+"/theme", url.Values{"theme": {ThemeAMOLED}}); code != http.StatusSeeOther {
		t.Fatalf("владелец: %d", code)
	}

	guest := jarClient(t)
	resp, err := guest.PostForm(ts.URL+"/guest", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("гостевой вход: %d", resp.StatusCode)
	}
	if code, _ := postForm(t, guest, ts.URL+"/theme", url.Values{"theme": {ThemeLight}}); code != http.StatusSeeOther {
		t.Fatalf("гость: %d", code)
	}
	_, gbody := get(t, guest, ts.URL+"/n/"+escapePath("Заметка.md"))
	if !strings.Contains(gbody, `data-theme="light"`) {
		t.Fatal("у гостя не применилась light")
	}

	// Тема гостя — cookie браузера, а не запись на сервере: новый гостевой
	// клиент (чистая банка cookie) получает дефолт.
	guest2 := jarClient(t)
	resp, err = guest2.PostForm(ts.URL+"/guest", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, body := get(t, guest2, ts.URL+"/n/"+escapePath("Заметка.md")); !strings.Contains(body, `data-theme="deepseek"`) {
		t.Fatal("тема гостя сохранилась на сервере — должна быть только в cookie")
	}
	raw, err := os.ReadFile(themeFile)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("файл тем: %v", err)
	}
	if strings.Contains(string(raw), "guest") {
		t.Fatalf("гость попал в файл тем: %s", raw)
	}

	// Владелец остаётся на amoled: гостевая cookie его не касается.
	_, obody := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md"))
	if !strings.Contains(obody, `data-theme="amoled"`) {
		t.Fatal("тема гостя перекрасила владельца")
	}
}

func TestThemeRejectsInvalidAndAnonymous(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })
	if code, _ := postForm(t, c, ts.URL+"/theme", url.Values{"theme": {ThemeAMOLED}}); code != http.StatusUnauthorized {
		t.Fatalf("аноним: %d, ждали 401", code)
	}
	login(t, ts, c)
	if code, _ := postForm(t, c, ts.URL+"/theme", url.Values{"theme": {"evil"}}); code != http.StatusBadRequest {
		t.Fatalf("неизвестная тема: %d, ждали 400", code)
	}
	if code, _ := get(t, c, ts.URL+"/theme"); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /theme: %d, ждали 405", code)
	}
}

func TestTrashMovedToSidebarFooter(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)
	_, body := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md"))

	if strings.Contains(body, `>корзина</a>`) {
		t.Fatal("кнопка «корзина» осталась в шапке")
	}
	if !strings.Contains(body, `class="btn sb-trash"`) || !strings.Contains(body, `🗑`) {
		t.Fatal("в сайдбаре нет маленькой кнопки корзины")
	}
	if !strings.Contains(body, `class="btn sb-new"`) {
		t.Fatal("пропала кнопка «новая заметка»")
	}
	if !strings.Contains(body, `id="theme-btn"`) {
		t.Fatal("на месте корзины нет кнопки темы")
	}
}

// headOf — первые n символов тела, чтобы не заваливать вывод целой страницей.
func headOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

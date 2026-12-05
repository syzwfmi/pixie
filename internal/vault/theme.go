package vault

// theme.go — тема оформления, привязанная к аккаунту.
//
// Выбор темы — не «настройка браузера»: владелец заходит и с телефона, и с
// PC, и ожидает ту же тему. Поэтому тема владельца и редактора хранится рядом
// с vault.json (ThemeFile), ключ — имя аккаунта, и страница приходит уже в
// нужной теме без «мигания» из localStorage.
//
// Гость — исключение: у него нет пароля и своего аккаунта, поэтому сервер
// ему ничего не пишет. Его тема живёт в обычной cookie браузера: у каждого
// гостевого устройства своя, файл состояния не растёт.
//
// Файл маленький и необязательный: если его нет, битый JSON или запись не
// удалась, тема просто остаётся дефолтной — из-за оформления демон не падает.

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// ThemeDeepSeek — текущая тёмная тема (дефолт).
	ThemeDeepSeek = "deepseek"
	// ThemeAMOLED — чёрный фон для OLED: --bg ровно #000.
	ThemeAMOLED = "amoled"
	// ThemeLight — прежняя светлая тема (была через prefers-color-scheme).
	ThemeLight = "light"
	// Ниже — популярные готовые палитры: Dracula, Nord, Gruvbox. Значения
	// взяты из официальных схем, а не подобраны на глаз.
	ThemeDracula = "dracula"
	ThemeNord    = "nord"
	ThemeGruvbox = "gruvbox"
	// Шуточные темы: Hello Kitty (розово-белая) и SpongeBob (жёлтый акцент
	// на глубоководном синем).
	ThemeKitty = "kitty"
	ThemeBob   = "bob"

	themeDefault = ThemeDeepSeek
	// themeCookieName — тема гостя. Только для RoleGuest: владелец и
	// редактор получают тему из файла, cookie им не нужна.
	themeCookieName = "vault_theme"
	// themeCookieAge — год; тема не секрет, продлевать нечего.
	themeCookieAge = 365 * 24 * 60 * 60
)

// themeDef — тема для меню и <meta name="theme-color">. Color — фон темы
// (--bg): по нему браузер красит строку статуса, а меню рисует кружок.
type themeDef struct {
	ID    string
	Label string
	Color string
}

// themeDefs — единственный список допустимых значений, он же порядок меню:
// проверка формы, фильтрация файла при загрузке и рендер списка берут его
// отсюда, чтобы новая тема не забывалась в одном из трёх мест.
var themeDefs = []themeDef{
	{ThemeDeepSeek, "deepseek", "#0f1115"},
	{ThemeAMOLED, "amoled", "#000000"},
	{ThemeDracula, "dracula", "#282a36"},
	{ThemeNord, "nord", "#2e3440"},
	{ThemeGruvbox, "gruvbox", "#282828"},
	{ThemeLight, "светлая", "#f7f8fa"},
	{ThemeKitty, "hello kitty", "#fff4f8"},
	{ThemeBob, "спанч боб", "#0b2e4a"},
}

// themeByID ищет тему в списке.
func themeByID(name string) (themeDef, bool) {
	for _, d := range themeDefs {
		if d.ID == name {
			return d, true
		}
	}
	return themeDef{}, false
}

// validTheme — единственный список допустимых значений: он же используется
// для проверки формы и для фильтрации файла при загрузке.
func validTheme(name string) bool {
	_, ok := themeByID(name)
	return ok
}

// themeColor — значение <meta name="theme-color"> для строки статуса браузера.
func themeColor(name string) string {
	if d, ok := themeByID(name); ok {
		return d.Color
	}
	return themeDefs[0].Color
}

// themeStore — map[имя аккаунта]тема. nil-путь означает «только в памяти»:
// так работают тесты и запуск без конфига.
type themeStore struct {
	mu   sync.Mutex
	path string
	m    map[string]string
}

// loadThemes читает файл тем. Ошибка чтения не фатальна: возвращается пустое
// хранилище и ошибка для журнала.
func loadThemes(path string) (*themeStore, error) {
	t := &themeStore{path: path, m: map[string]string{}}
	if path == "" {
		return t, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return t, nil
		}
		return t, err
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return t, err
	}
	dirty := false
	for user, theme := range m {
		// Старые файлы могли сохранить гостя, когда он ещё писался на
		// сервере. Теперь тема гостя — cookie; ключ не загружаем, чтобы он
		// не переписывался обратно при следующем сохранении.
		if user == guestName || !validTheme(theme) {
			dirty = true
			continue
		}
		t.m[user] = theme
	}
	// Заодно чистим файл от гостевого ключа: иначе он останется там
	// навсегда и будет выглядеть как «сервер помнит гостя».
	if dirty {
		_ = t.saveLocked()
	}
	return t, nil
}

// get возвращает тему аккаунта или дефолтную.
func (t *themeStore) get(user string) string {
	if t == nil {
		return themeDefault
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if theme, ok := t.m[user]; ok && validTheme(theme) {
		return theme
	}
	return themeDefault
}

// set запоминает тему и сразу пишет файл. Ошибка записи возвращается наверх:
// обработчик ответит 500, но в памяти выбор всё равно останется.
func (t *themeStore) set(user, theme string) error {
	if t == nil || user == "" || !validTheme(theme) {
		return errors.New("тема: неверный аккаунт или тема")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m[user] == theme {
		return nil
	}
	t.m[user] = theme
	if t.path == "" {
		return nil
	}
	return t.saveLocked()
}

// saveLocked пишет JSON атомарно: временный файл в той же папке и rename.
// Иначе оборванная запись оставит битый файл, и темы сбросятся у всех.
func (t *themeStore) saveLocked() error {
	raw, err := json.MarshalIndent(t.m, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(t.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".themes-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, t.path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// themeKey — под каким именем хранить тему роли. Пусто — аноним или гость:
// анониму тема не нужна, у гостя она в cookie (см. themeFor).
func (s *Server) themeKey(role Role) string {
	switch role {
	case RoleOwner:
		return strings.TrimSpace(s.cfg.User)
	case RoleEditor:
		return strings.TrimSpace(s.cfg.EditorUser)
	}
	return ""
}

// themeFor — тема текущего запроса для шаблона. Гость читает cookie, которую
// ему поставил POST /theme; владелец и редактор — файл за аккаунтом.
func (s *Server) themeFor(r *http.Request, role Role) string {
	if role == RoleGuest {
		if c, err := r.Cookie(themeCookieName); err == nil && validTheme(c.Value) {
			return c.Value
		}
		return themeDefault
	}
	if key := s.themeKey(role); key != "" {
		return s.themes.get(key)
	}
	return themeDefault
}

package vault

// login_next_test.go — после входа человек попадает туда, куда шёл:
// на заметку, с якорем заголовка и без. И «next» нельзя подменить чужим сайтом.

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestLoginReturnsToDeepLink(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)

	// Неавторизованный запрос глубокой ссылки — форма входа с next.
	code, body := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md"))
	if code != http.StatusOK || !strings.Contains(body, `name="next"`) {
		t.Fatalf("форма входа без next: %d", code)
	}
	if !strings.Contains(body, escapePath("Заметка.md")) {
		t.Fatalf("в next нет пути заметки")
	}

	// После входа — обратно на заметку.
	resp, err := c.PostForm(ts.URL+"/login", url.Values{
		"user": {"u"}, "password": {testPass},
		"next": {"/n/" + escapePath("Заметка.md")},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if dec, err := url.PathUnescape(loc); err == nil {
		loc = dec // Location приходит URL-кодированным
	}
	if !strings.Contains(loc, "Заметка.md") {
		t.Fatalf("после входа ушли на %q", loc)
	}
}

func TestLoginNextAnchorSurvives(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	next := "/n/" + escapePath("Заметка.md") + "#%D0%B7%D0%B0%D0%B3%D0%BE%D0%BB%D0%BE%D0%B2%D0%BE%D0%BA"
	resp, err := c.PostForm(ts.URL+"/login", url.Values{
		"user": {"u"}, "password": {testPass}, "next": {next},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "#") {
		t.Fatalf("якорь заголовка потерян: %q", loc)
	}
}

func TestLoginNextRejectsForeignURL(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	for _, bad := range []string{
		"https://evil.example/", "//evil.example/", "javascript:alert(1)", "evil.example",
	} {
		resp, err := c.PostForm(ts.URL+"/login", url.Values{
			"user": {"u"}, "password": {testPass}, "next": {bad},
		})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		loc := resp.Header.Get("Location")
		if strings.Contains(loc, "evil.example") || strings.HasPrefix(loc, "javascript") {
			t.Fatalf("next=%q увёл на %q", bad, loc)
		}
		// после каждого входа cookie уже стоит — сбрасываем
		if code, _ := postForm(t, c, ts.URL+"/logout", url.Values{}); code != http.StatusSeeOther {
			t.Fatalf("logout: %d", code)
		}
	}
}

func TestSafeNextUnit(t *testing.T) {
	cases := []struct{ raw, base, want string }{
		{"", "/vault", ""},
		{"/n/x.md", "/vault", "/vault/n/x.md"},
		{"/vault/n/x.md#a", "/vault", "/vault/n/x.md#a"},
		{"//evil.com", "/vault", ""},
		{"https://evil.com", "/vault", ""},
		{"evil", "/vault", ""},
		{"javascript:alert(1)", "/vault", ""},
		{"/n/x.md", "", "/n/x.md"},
	}
	for _, c := range cases {
		if got := safeNext(c.raw, c.base); got != c.want {
			t.Errorf("safeNext(%q,%q)=%q, ждали %q", c.raw, c.base, got, c.want)
		}
	}
}
func TestGuestLoginReturnsToDeepLink(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })

	// Страница входа по глубокой ссылке: кнопка «войти как гость» несёт next
	// (это GET-форма с скрытым полем), а не голую ссылку /guest.
	code, body := get(t, c, ts.URL+"/n/"+escapePath("Заметка.md"))
	if code != http.StatusOK {
		t.Fatalf("страница входа: %d", code)
	}
	if !strings.Contains(body, `action="/guest"`) || !strings.Contains(body, `name="next"`) {
		t.Fatalf("нет гостевого входа с next:\n%s", body)
	}

	// Гостевой вход переводит обратно на заметку.
	next := "/n/" + escapePath("Заметка.md")
	resp, err := c.PostForm(ts.URL+"/guest", url.Values{"next": {next}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.PathUnescape(resp.Header.Get("Location"))
	if !strings.Contains(loc, "Заметка.md") {
		t.Fatalf("гость ушёл на %q", loc)
	}
}

func TestAPISessionReportsRole(t *testing.T) {
	ts, c, _ := startTestServer(t, func(cfg *Config) { cfg.Guest = true })
	if code, got := getJSON(t, c, ts.URL+"/api/session"); code != 200 || got["logged"] != false {
		t.Fatalf("без входа: %d %v", code, got)
	}
	if code, _ := postForm(t, c, ts.URL+"/guest", url.Values{}); code != http.StatusSeeOther {
		t.Fatal("гостевой вход не сработал")
	}
	code, got := getJSON(t, c, ts.URL+"/api/session")
	cap0, _ := got["capabilities"].(map[string]any)
	if code != 200 || got["logged"] != true || got["role"] != "гость" || cap0["write"] != false {
		t.Fatalf("гость: %d %v", code, got)
	}
}

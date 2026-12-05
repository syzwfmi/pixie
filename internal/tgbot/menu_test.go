package tgbot

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pixie/internal/svc"
)

func TestParseCallback(t *testing.T) {
	cases := []struct {
		data             string
		kind, action, nm string
	}{
		{"", "home", "", ""},
		{"h", "home", "", ""},
		{"s|warpp", "card", "", "warpp"},
		{"a|restart|warpp", "act", "restart", "warpp"},
		{"a|stop|com.pixie.pxe", "act", "stop", "com.pixie.pxe"},
		{"l|vault", "log", "", "vault"},
		{"p", "portal", "", ""},
		{"a|restart", "bad", "", ""},
		{"zzz", "bad", "", ""},
	}
	for _, c := range cases {
		kind, action, nm := parseCallback(c.data)
		if kind != c.kind || action != c.action || nm != c.nm {
			t.Errorf("parseCallback(%q) = (%q,%q,%q), want (%q,%q,%q)",
				c.data, kind, action, nm, c.kind, c.action, c.nm)
		}
	}
}

// Telegram разрешает не больше 64 байт в callback_data — метки служб должны
// укладываться с любым действием.
func TestCallbackDataFits(t *testing.T) {
	for _, u := range svc.Catalog("/a", "/b") {
		for _, s := range []string{
			cbCard + u.Name,
			cbLog + u.Name,
			cbAct + "stop|" + u.Name,
			cbAct + "restart|" + u.Name,
		} {
			if len(s) > 64 {
				t.Errorf("callback_data %q: %d байт > 64", s, len(s))
			}
		}
	}
}

func TestHomeListsUnits(t *testing.T) {
	units := svc.Catalog("/a", "/b")
	m := &Menu{
		Units:     units,
		PanelURL:  "http://192.168.1.10:8081/panel/",
		PortalURL: func() string { return "tcp://example.test:36711" },
	}
	text, mk := m.Home()
	if !strings.Contains(text, fmt.Sprintf("из %d", len(units))) {
		t.Errorf("в шапке нет счётчика служб: %q", text)
	}
	if mk == nil || len(mk.Inline) == 0 {
		t.Fatal("пустая клавиатура")
	}
	cards := map[string]bool{}
	var urls []string
	portal := false
	for _, row := range mk.Inline {
		for _, b := range row {
			if strings.HasPrefix(b.Data, cbCard) {
				cards[strings.TrimPrefix(b.Data, cbCard)] = true
			}
			if b.Data == cbPortal {
				portal = true
			}
			if b.URL != "" {
				urls = append(urls, b.URL)
			}
		}
	}
	for _, u := range units {
		if !cards[u.Name] {
			t.Errorf("в меню нет кнопки службы %q", u.Name)
		}
	}
	// tcp://-ссылку Telegram не принимает в URL-кнопке — она уходит текстом.
	if !portal {
		t.Error("нет кнопки портала")
	}
	if len(urls) != 1 || urls[0] != m.PanelURL {
		t.Errorf("ожидалась только URL-кнопка панели, получили %v", urls)
	}
	if raw := mk.JSON(); !strings.Contains(raw, `"inline_keyboard"`) {
		t.Errorf("Markup.JSON не похож на reply_markup: %s", raw)
	}
}

// Serve должен ответить на callback и отредактировать именно то сообщение,
// в котором нажали кнопку, — без реального Telegram.
func TestServeEditsMessage(t *testing.T) {
	var paths []string
	var lastForm map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		paths = append(paths, r.URL.Path)
		lastForm = r.PostForm
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
	}))
	defer srv.Close()

	b := &Bot{api: srv.URL, http: srv.Client(), logf: func(string, ...any) {}}
	m := &Menu{Units: svc.Catalog("/a", "/b")}
	cq := &CallbackQuery{
		ID:      "cb1",
		Data:    cbCard + "warpp",
		Message: &Message{ID: 42, Chat: Chat{ID: 7}},
	}
	m.Serve(context.Background(), b, cq)

	if len(paths) != 2 {
		t.Fatalf("ожидались answerCallbackQuery + editMessageText, получили %v", paths)
	}
	if !strings.HasSuffix(paths[0], "/answerCallbackQuery") || !strings.HasSuffix(paths[1], "/editMessageText") {
		t.Fatalf("неверный порядок вызовов: %v", paths)
	}
	if got := lastForm["message_id"][0]; got != "42" {
		t.Errorf("правится не то сообщение: %s", got)
	}
	if got := lastForm["chat_id"][0]; got != "7" {
		t.Errorf("не тот чат: %s", got)
	}
	if text := lastForm["text"][0]; !strings.Contains(text, "warpp") {
		t.Errorf("в карточке нет имени службы: %q", text)
	}
	// warpp здесь выключен (launchctl на этой платформе недоступен) → «запустить».
	if mk := lastForm["reply_markup"][0]; !strings.Contains(mk, "запустить") {
		t.Errorf("нет кнопки запуска: %s", mk)
	}
}

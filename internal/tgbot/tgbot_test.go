package tgbot

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLoadInheritsNotify — пустые token/chat_id/proxy подтягиваются из notify.json.
func TestLoadInheritsNotify(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "notify.json"),
		[]byte(`{"bot_token":"123:ABC","chat_id":42,"proxy":"socks5://127.0.0.1:1082"}`), 0o600)
	os.WriteFile(filepath.Join(dir, "tgbot.json"),
		[]byte(`{"enabled":true}`), 0o600)
	c, err := Load(filepath.Join(dir, "tgbot.json"), filepath.Join(dir, "notify.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c.BotToken != "123:ABC" || c.ChatID != 42 || c.Proxy != "socks5://127.0.0.1:1082" {
		t.Fatalf("наследование не сработало: %+v", c)
	}
}

// TestLoadOwnOverrides — заданные в tgbot.json поля не перетираются notify.json.
func TestLoadOwnOverrides(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "notify.json"),
		[]byte(`{"bot_token":"123:OLD","chat_id":1}`), 0o600)
	os.WriteFile(filepath.Join(dir, "tgbot.json"),
		[]byte(`{"bot_token":"456:NEW","chat_id":7}`), 0o600)
	c, err := Load(filepath.Join(dir, "tgbot.json"), filepath.Join(dir, "notify.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c.BotToken != "456:NEW" || c.ChatID != 7 {
		t.Fatalf("свои поля перекрыты: %+v", c)
	}
}

// TestNotifyForm — Notify шлёт форму правильного вида (перехват транспорта).
func TestNotifyForm(t *testing.T) {
	var gotBody, gotPath string
	rt := func(req *http.Request) (*http.Response, error) {
		gotPath = req.URL.Path
		b := make([]byte, 4096)
		n, _ := req.Body.Read(b)
		gotBody = string(b[:n])
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"ok":true,"result":{}}`)),
			Header:     make(http.Header),
		}, nil
	}
	b := New(Config{BotToken: "t:tok", ChatID: 42}, nil)
	b.http = &http.Client{Transport: roundTripperFunc(rt)}
	if err := b.Notify(context.Background(), "привет из pixie"); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/bott:tok/sendMessage" {
		t.Fatalf("путь %q", gotPath)
	}
	if !strings.Contains(gotBody, "chat_id=42") || !strings.Contains(gotBody, url.QueryEscape("привет из pixie")) {
		t.Fatalf("тело запроса неожиданное: %q", gotBody)
	}
}

// TestPollForm — getUpdates шлёт offset/timeout и разбирает ответ.
func TestPollForm(t *testing.T) {
	var gotBody string
	rt := func(req *http.Request) (*http.Response, error) {
		b := make([]byte, 4096)
		n, _ := req.Body.Read(b)
		gotBody = string(b[:n])
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"ok":true,"result":[{"update_id":5,"message":{"chat":{"id":42},"from":{"id":42},"text":"/url"}}]}`)),
			Header:     make(http.Header),
		}, nil
	}
	b := New(Config{BotToken: "t:tok", ChatID: 42}, nil)
	b.http = &http.Client{Transport: roundTripperFunc(rt)}
	ups, err := b.Poll(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, "offset=4") || !strings.Contains(gotBody, "timeout=25") {
		t.Fatalf("getUpdates тело: %q", gotBody)
	}
	if len(ups) != 1 || ups[0].ID != 5 || ups[0].Message == nil || ups[0].Message.Text != "/url" {
		t.Fatalf("update разобран неверно: %+v", ups)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

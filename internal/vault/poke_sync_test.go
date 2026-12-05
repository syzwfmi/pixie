package vault

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// newTrigServer — сервер с файлом-триггером и тестовым bcrypt-хешем.
func newTrigServer(t *testing.T, dir, trig string) *Server {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(testPass), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(Config{
		Title: "тест", User: "vault", Root: dir, Hash: string(hash), Secret: "test-secret",
		SyncTrigger: trig,
	}, "test", func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// TestTouchTriggerAfterSave — успешное сохранение трогает файл-триггер
// (демон-наблюдатель запускает синк, увидев свежий mtime), сбой сохранения
// не трогает.
func TestTouchTriggerAfterSave(t *testing.T) {
	_, dir := newTestVault(t)
	trig := filepath.Join(t.TempDir(), "sync.now")
	srv := newTrigServer(t, dir, trig)
	tok := srv.auth.Token(time.Now())

	// сбойное сохранение (плохой путь) — триггера нет
	form := url.Values{"path": {"../escape.md"}, "content": {"x"}}
	req := httptest.NewRequest(http.MethodPost, "/save", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: tok})
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if _, err := os.Stat(trig); !os.IsNotExist(err) {
		t.Fatal("триггер создан при неудачном сохранении")
	}

	// нормальное сохранение — триггер есть
	form = url.Values{"path": {"Inbox.md"}, "content": {"# Inbox\nобновлено\n"}}
	req = httptest.NewRequest(http.MethodPost, "/save", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: tok})
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save: код %d, ждали 303", rec.Code)
	}
	if _, err := os.Stat(trig); err != nil {
		t.Fatalf("триггер не создан после сохранения: %v", err)
	}
}

// TestTouchTriggerEmptyConfig — без sync_trigger ничего не пишется и не падает.
func TestTouchTriggerEmptyConfig(t *testing.T) {
	_, dir := newTestVault(t)
	trig := filepath.Join(t.TempDir(), "sync.now")
	srv := newTrigServer(t, dir, "")
	_ = trig
	srv.touchTrigger() // не должно паниковать
	tok := srv.auth.Token(time.Now())
	form := url.Values{"path": {"Inbox.md"}, "content": {"x"}}
	req := httptest.NewRequest(http.MethodPost, "/save", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: tok})
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save без триггера сломался: %d", rec.Code)
	}
}

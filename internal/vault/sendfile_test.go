package vault

// sendfile_test.go — на iOS sendfile(2) запрещён (SIGSYS), и Go вызывает его
// сам, когда у ответа есть io.ReaderFrom. Проверяем, что обёртка его прячет и
// что файл при этом отдаётся целиком.

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestNoSendfileHidesReaderFrom(t *testing.T) {
	var seen http.ResponseWriter
	h := NoSendfile(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = w
		w.WriteHeader(http.StatusNoContent)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))

	if seen == nil {
		t.Fatal("обработчик не вызван")
	}
	if _, ok := seen.(io.ReaderFrom); ok {
		t.Fatal("ответ умеет io.ReaderFrom — Go снова уйдёт в sendfile и убьёт демон на iOS")
	}
	if _, ok := seen.(io.Writer); !ok {
		t.Fatal("ответ перестал быть io.Writer")
	}
}

func TestFileServedWhole(t *testing.T) {
	ts, c, dir := startTestServer(t, nil)
	login(t, ts, c)

	// 3 МиБ не кратного размеру буфера: если копирование обрежется, тест это
	// увидит по длине.
	blob := bytes.Repeat([]byte("0123456789abcdef"), 196608)
	if err := os.WriteFile(filepath.Join(dir, "Проекты", "большой.bin"), blob, 0o644); err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(ts.URL + "/files/" + escapePath("Проекты/большой.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("файл: %d", resp.StatusCode)
	}
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(blob) {
		t.Fatalf("отдано %d байт из %d", len(got), len(blob))
	}
}

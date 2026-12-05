package vault

// static_test.go — вшитые ассеты pdf.js. Вьюер тяжёлый (~1,5 МБ), канал за
// Funnel узкий, поэтому проверяем то, от чего зависит скорость: gzip, длинный
// кеш, отказ без входа и то, что путь не выводит за пределы assets.

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"
)

// staticClient — клиент без авто-распаковки: иначе Go-транспорт сам снимет
// Content-Encoding, и проверить gzip по заголовкам не получится.
func staticClient(jar http.CookieJar) *http.Client {
	return &http.Client{
		Jar:       jar,
		Transport: &http.Transport{DisableCompression: true},
	}
}

func TestStaticNeedsLogin(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)

	resp, err := c.Get(ts.URL + "/static/pdf.min.js")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ассет без входа: код %d, ожидался 401", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) != 0 {
		t.Fatalf("без входа отдано %d байт тела", len(body))
	}
}

func TestStaticGzipAndCache(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	gz := staticClient(c.Jar)
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/static/pdf.min.js", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := gz.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("ассет: код %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("нет gzip: Content-Encoding=%q", got)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("нет длинного кеша: Cache-Control=%q", cc)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("тип ассета: %q", ct)
	}
	if n := resp.Header.Get("Content-Length"); n == "" || n == "0" {
		t.Fatalf("нет Content-Length у gzip: %q", n)
	}

	packed, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatalf("тело не gzip: %v", err)
	}
	defer zr.Close()
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("распаковка: %v", err)
	}
	// Это действительно pdf.js, а не пустышка и не html страницы логина.
	if len(plain) < 100_000 {
		t.Fatalf("ассет подозрительно мал: %d байт", len(plain))
	}
	if !bytes.Contains(plain, []byte("pdfjsLib")) {
		t.Fatal("в теле нет pdfjsLib — отдан не тот файл")
	}
	// Сжатие должно реально экономить канал.
	if len(packed) >= len(plain)/2 {
		t.Fatalf("gzip почти не сжал: %d из %d", len(packed), len(plain))
	}
}

func TestStaticPlain(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	plain := staticClient(c.Jar) // без Accept-Encoding
	resp, err := plain.Get(ts.URL + "/static/pdf.worker.min.js")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("worker: код %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("без Accept-Encoding пришёл %q", got)
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) < 100_000 || !bytes.Contains(body, []byte("pdfjs")) {
		t.Fatalf("worker не тот: %d байт", len(body))
	}
}

// TestPDFViewerTemplate — регрессия на две вещи, каждая из которых уже
// ломала просмотр: null в appendChild (модалка оставалась скрытой) и
// отсутствие disableStream (pdf.js качал весь файл в обход range).
func TestPDFViewerTemplate(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)
	code, body := get(t, c, ts.URL+"/")
	if code != 200 {
		t.Fatalf("главная: код %d", code)
	}
	for _, want := range []string{
		"if(node)body.appendChild(node)",
		"disableStream:true",
		"disableAutoFetch:true",
		"/static/pdf.min.js",
		"/static/pdf.worker.min.js",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("в странице нет %q", want)
		}
	}
}

func TestStaticTraversalAndMissing(t *testing.T) {
	ts, c, _ := startTestServer(t, nil)
	login(t, ts, c)

	// ../.. не должен вывести за пределы вшитого каталога. ServeMux сам
	// «выпрямляет» путь редиректом — это нормально, лишь бы не 200.
	for _, p := range []string{"/static/..%2fassets.go", "/static/../assets.go", "/static/нет.js"} {
		resp, err := c.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("%s: отдано 200", p)
		}
		if loc := resp.Header.Get("Location"); loc != "" {
			next, err := c.Get(ts.URL + loc)
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, next.Body)
			next.Body.Close()
			if next.StatusCode != http.StatusNotFound {
				t.Fatalf("%s → %s: код %d, ожидался 404", p, loc, next.StatusCode)
			}
		} else if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: код %d, ожидался 404", p, resp.StatusCode)
		}
	}
}

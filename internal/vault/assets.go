package vault

// assets.go — статические тяжёлые ассеты (pdf.js, KaTeX, Chart.js), вшитые в
// бинарник.
//
// Зачем: на телефоне за Funnel канал ~200 КБ/с и периодически рвётся, поэтому
// весь PDF (до 26 МБ) тянуть нельзя. pdf.js умеет догружать страницы
// range-запросами к /files/, а сам вьюер ~1,5 МБ — их и отдаём здесь.
// KaTeX и Chart.js — наоборот, целиком, но тоже лениво: скрипт грузится с
// сервера, только когда в заметке есть формулы или ```chart.
//
// Ассеты отдаются с gzip (js жмётся втрое) и с длинным кешем: файлы
// неизменны, поэтому повторно по сети не ходят.

import (
	"compress/gzip"
	"crypto/sha1"
	"encoding/hex"
	"embed"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
)

//go:embed all:assets
var assetsFS embed.FS

type staticAsset struct {
	raw  []byte
	gzip []byte
	ct   string
}

var (
	assetsOnce sync.Once
	assetsMap  map[string]*staticAsset
)

func loadAssets() {
	assetsMap = make(map[string]*staticAsset)
	var walk func(dir string)
	walk = func(dir string) {
		entries, err := assetsFS.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			name := path.Join(dir, e.Name())
			if e.IsDir() {
				walk(name)
				continue
			}
			raw, err := assetsFS.ReadFile(name)
			if err != nil {
				continue
			}
			var buf strings.Builder
			zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
			_, _ = zw.Write(raw)
			_ = zw.Close()
			// Имя в URL — путь внутри assets без префикса: assets/fonts/x.woff2
			// отдаётся как /static/fonts/x.woff2.
			rel := strings.TrimPrefix(name, "assets/")
			assetsMap[rel] = &staticAsset{raw: raw, gzip: []byte(buf.String()), ct: contentType(rel)}
		}
	}
	walk("assets")
}

func contentType(name string) string {
	switch {
	case strings.HasSuffix(name, ".css"):
		return "text/css; charset=utf-8"
	case strings.HasSuffix(name, ".woff2"):
		return "font/woff2"
	case strings.HasSuffix(name, ".json"):
		return "application/json; charset=utf-8"
	default:
		return "application/javascript; charset=utf-8"
	}
}

// assetVersion — короткий хэш содержимого ассета. Ассеты кэшируются как
// immutable (max-age=31536000), и правка vault.js иначе не доехала бы до
// браузера: URL-то не меняется. Шаблон подставляет ?v=<хэш>.
func assetVersion(name string) string {
	assetsOnce.Do(loadAssets)
	a, ok := assetsMap[name]
	if !ok {
		return "0"
	}
	sum := sha1.Sum(a.raw)
	return hex.EncodeToString(sum[:6])
}

// handleStatic отдаёт файл из assets по имени. Пути вида /static/pdf.min.js
// и /static/fonts/KaTeX_Main-Regular.woff2.
func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	// Ассеты нужны только вошедшему: отдаём вьюер после логина, чужим — 401.
	if !s.loggedIn(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	name := path.Clean(strings.TrimPrefix(r.URL.Path, "/static/"))
	if name == "." || name == "/" || strings.HasPrefix(name, "../") {
		s.fail(w, http.StatusNotFound, "нет ассета")
		return
	}
	assetsOnce.Do(loadAssets)
	a, ok := assetsMap[name]
	if !ok {
		s.fail(w, http.StatusNotFound, "нет ассета")
		return
	}
	w.Header().Set("Content-Type", a.ct)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Vary", "Accept-Encoding")
		w.Header().Set("Content-Length", itoa(len(a.gzip)))
		if r.Method == http.MethodHead {
			return
		}
		_, _ = io.Copy(w, strings.NewReader(string(a.gzip)))
		return
	}
	w.Header().Set("Content-Length", itoa(len(a.raw)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(a.raw)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

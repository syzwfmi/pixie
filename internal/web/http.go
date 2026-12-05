// Package web — HTTP-часть pixie: раздача boot-артефактов (:80) и отдельный
// листенер «только панель» (:8081) для Tailscale Funnel.
//
// Пакет ничего не знает про PXE-сервер: boot.ipxe, ядро и initrd — это просто
// файлы в каталоге, поэтому загрузка по сети работает и в сборке без
// proxyDHCP/TFTP, если клиент уже знает адрес. Панель приходит снаружи как
// http.Handler — web не создаёт её сам.
package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

// Options — параметры статического сервера boot-артефактов.
type Options struct {
	Root  string       // каталог с boot.ipxe, vmlinuz-*, initrd*
	Port  int          // обычно 80
	Panel http.Handler // /panel, может быть nil
	Logf  func(string) *log.Logger
}

// ServeStatic поднимает :Port с /healthz, /panel и статикой из Root.
func ServeStatic(o Options) error {
	s := &static{root: o.Root, log: o.logger("http")}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthz)
	if o.Panel != nil {
		// Отдельный обработчик, чтобы статика внизу не перехватывала панель
		// как файл. Тот же экземпляр обслуживает и :8081.
		mux.Handle("/panel", o.Panel)
		mux.Handle("/panel/", o.Panel)
	}
	mux.Handle("/", s)

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", o.Port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          s.log,
	}
	s.log.Printf("HTTP on 0.0.0.0:%d root=%s", o.Port, s.root)
	return srv.ListenAndServe()
}

// ServePanelOnly — отдельный порт, отдающий только панель.
//
// Зачем: публикация наружу (Tailscale Funnel, обратный прокси на другой
// машине) должна открывать панель, а не весь HTTP-корень с ядром, initrd и
// boot.ipxe. Порт живёт на 0.0.0.0, потому что Funnel/portproxy может стоять
// на другой машине; кому можно — решает пароль панели, а не адрес.
func ServePanelOnly(listen string, panel http.Handler, logf func(string) *log.Logger) error {
	return ServePanelOnlyCtx(context.Background(), listen, panel, logf)
}

// ServePanelOnlyCtx — то же, но с корректной остановкой по ctx.
//
// Без этого панель на SIGTERM висела все 5 с, пока host.Runner ждал
// ListenAndServe: супервизор на Android успевал отсчитать весь grace и прислать
// SIGKILL. Shutdown закрывает листенер сразу, доигрывая текущие запросы.
func ServePanelOnlyCtx(ctx context.Context, listen string, panel http.Handler, logf func(string) *log.Logger) error {
	lg := logf("panel")

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthz)
	// Всё остальное — панели: она сама решает, отдать интерфейс по своему
	// адресу или заглушку. Редирект с / на /panel/ больше не нужен — он
	// выдавал, что на порту живёт админка.
	mux.Handle("/", panel)

	srv := &http.Server{
		Addr:              listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          lg,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			lg.Printf("shutdown: %v", err)
		}
	}()
	lg.Printf("panel-only HTTP on %s", listen)
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

type static struct {
	root string
	log  *log.Logger
}

func (o Options) logger(name string) *log.Logger {
	if o.Logf == nil {
		return log.New(nullWriter{}, "["+name+"] ", log.LstdFlags)
	}
	return o.Logf(name)
}

type nullWriter struct{}

func (nullWriter) Write(p []byte) (int, error) { return len(p), nil }

type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (c *countingWriter) WriteHeader(code int) {
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n += int64(n)
	return n, err
}

func (s *static) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	began := time.Now()
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}

	path := filepath.Join(s.root, filepath.Clean("/"+r.URL.Path))
	if strings.HasSuffix(path, "/") || r.URL.Path == "/" {
		path = filepath.Join(path, "index.html")
	}
	if strings.HasSuffix(path, ".ipxe") {
		w.Header().Set("Cache-Control", "no-store")
	}
	http.ServeFile(cw, r, path)
	s.log.Printf("%s %s %s -> %d %d bytes in %s", r.RemoteAddr, r.Method, r.URL.Path, cw.status, cw.n, time.Since(began).Round(time.Millisecond))
}

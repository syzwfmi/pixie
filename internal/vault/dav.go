package vault

// dav.go — WebDAV-доступ к той же папке заметок, чтобы Obsidian синхронизировался
// сам (плагин WebDAV Sync / Remotely Save), без rclone и планировщика.
//
// Почему отдельный слушатель, а не маршрут в общем mux: Tailscale Funnel
// срезает префикс пути (`--set-path=/vault` → процесс видит «/»). Если положить
// WebDAV рядом с UI, то PROPFIND на «/» после срезания попал бы в обработчик
// главной страницы, и отличить одно от другого было бы нечем. Отдельный порт
// (по умолчанию 127.0.0.1:8091) решает это: там живёт только DAV, и префикс
// роли не играет. Запросы принимаются и с «/dav», и без него — на случай, если
// Funnel префикс не срежет.
//
// Авторизация — HTTP Basic по тем же user/hash, что и веб-вход (или по своим из
// блока "dav"), с тем же счётчиком промахов. Write-методы уважают read_only.

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/net/webdav"
)

// DAVConfig — блок "dav" в etc/vault.json.
type DAVConfig struct {
	Enabled bool `json:"enabled"`
	// Listen — адрес прослушивания; пусто — 127.0.0.1:8091. Наружу его отдаёт
	// Funnel, поэтому по умолчанию только петля.
	Listen string `json:"listen,omitempty"`
	// User/Hash — необязательная отдельная пара для DAV (bcrypt). Если Hash
	// пуст, используется основная пара из конфига.
	User string `json:"user,omitempty"`
	Hash string `json:"hash,omitempty"`
}

// davFS — файловая система DAV поверх папки заметок. Отличается от webdav.Dir
// тем, что выставляет владельца (uid/gid из конфига) на созданные файлы:
// демон работает от root, а править по SSH удобнее от mobile.
type davFS struct {
	root     string
	uid, gid int
}

// local переводит имя DAV-ресурса в путь на диске и не даёт выйти за корень.
func (d *davFS) local(name string) (string, error) {
	clean := path.Clean("/" + name)
	p := filepath.Join(d.root, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
	if !within(d.root, p) {
		return "", os.ErrPermission
	}
	// Симлинк внутри vault не должен уводить за его пределы.
	if real, err := filepath.EvalSymlinks(p); err == nil && !within(d.root, real) {
		return "", os.ErrPermission
	}
	return p, nil
}

func (d *davFS) chown(p string) {
	if d.uid >= 0 || d.gid >= 0 {
		_ = os.Chown(p, d.uid, d.gid)
	}
}

func (d *davFS) Mkdir(_ context.Context, name string, perm os.FileMode) error {
	p, err := d.local(name)
	if err != nil {
		return err
	}
	if err := os.Mkdir(p, perm); err != nil {
		return err
	}
	d.chown(p)
	return nil
}

func (d *davFS) OpenFile(_ context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	p, err := d.local(name)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, flag, perm)
	if err != nil {
		return nil, err
	}
	if flag&(os.O_CREATE|os.O_TRUNC) != 0 {
		d.chown(p)
	}
	return f, nil
}

func (d *davFS) RemoveAll(_ context.Context, name string) error {
	p, err := d.local(name)
	if err != nil {
		return err
	}
	return os.RemoveAll(p)
}

func (d *davFS) Rename(_ context.Context, oldName, newName string) error {
	from, err := d.local(oldName)
	if err != nil {
		return err
	}
	to, err := d.local(newName)
	if err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	d.chown(to)
	return nil
}

func (d *davFS) Stat(_ context.Context, name string) (os.FileInfo, error) {
	p, err := d.local(name)
	if err != nil {
		return nil, err
	}
	return os.Stat(p)
}

// newDAVHandler собирает HTTP-обработчик: снятие необязательного /dav, Basic-
// авторизация, запрет записи в read_only и собственно webdav.Handler.
func newDAVHandler(v *Vault, auth *Auth, readOnly bool, logf func(string, ...any)) http.Handler {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	dav := &webdav.Handler{
		// Prefix пуст: путь разбираем сами, чтобы работать и со срезанным
		// Funnel-префиксом, и без него.
		Prefix:     "",
		FileSystem: &davFS{root: v.Root, uid: v.UID, gid: v.GID},
		LockSystem: webdav.NewMemLS(),
		Logger: func(r *http.Request, err error) {
			if err != nil {
				logf("dav: %s %s: %v", r.Method, r.URL.Path, err)
			}
		},
	}

	writeMethods := map[string]bool{
		"PUT": true, "DELETE": true, "MKCOL": true, "MOVE": true,
		"COPY": true, "PROPPATCH": true, "LOCK": true, "UNLOCK": true,
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/dav" {
			http.Redirect(w, r, "/dav/", http.StatusMovedPermanently)
			return
		}
		p = strings.TrimPrefix(p, "/dav")
		if p == "" {
			p = "/"
		}
		if !strings.HasPrefix(p, "/") {
			http.NotFound(w, r)
			return
		}
		r.URL.Path = p
		r.URL.RawPath = ""

		ip := clientIP(r)
		if auth.Locked(ip) {
			w.Header().Set("Retry-After", "300")
			http.Error(w, "слишком много попыток входа", http.StatusTooManyRequests)
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok || !auth.Check(user, pass) {
			if ok {
				auth.Fail(ip)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="pixie vault dav", charset="UTF-8"`)
			http.Error(w, "нужен логин и пароль", http.StatusUnauthorized)
			return
		}
		auth.Reset(ip)

		if readOnly && writeMethods[r.Method] {
			http.Error(w, "vault в режиме только чтения", http.StatusForbidden)
			return
		}
		// Без обёртки GET файла уходил бы через sendfile, а на iOS это SIGSYS
		// и падение демона (см. noSendfile в server.go).
		dav.ServeHTTP(noSendfile{w}, r)
	})
}

// DAVHandler возвращает обработчик или nil, если DAV выключен.
func (s *Server) DAVHandler() http.Handler { return s.dav }

// DAVListen — адрес для слушателя DAV ("" — выключен).
func (s *Server) DAVListen() string {
	if s.cfg.DAV == nil || !s.cfg.DAV.Enabled {
		return ""
	}
	if s.cfg.DAV.Listen == "" {
		return "127.0.0.1:8091"
	}
	return s.cfg.DAV.Listen
}

// checkDAVListen валидирует адрес до запуска: ошибка в конфиге не должна
// превращаться в «молча ничего не слушает».
func checkDAVListen(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("dav.listen %q: %w", addr, err)
	}
	if port == "" {
		return fmt.Errorf("dav.listen %q: нет порта", addr)
	}
	// Наружу DAV ходит через Funnel с петли; открытый в LAN порт без
	// необходимости — лишняя поверхность. Поэтому только петля по IP или
	// имя localhost, а не «любой адрес, кроме 0.0.0.0».
	if host != "localhost" {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("dav.listen %q: слушать только петлю (127.0.0.1:…)", addr)
		}
	}
	return nil
}

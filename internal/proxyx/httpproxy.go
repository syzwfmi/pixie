package proxyx

// httpproxy.go — HTTP/HTTPS forward proxy, сидящий на том же dialer'е, что и
// SOCKS-листенер. Включается отдельно (панель → http.listen), по умолчанию
// выключен: большинству клиентов хватает SOCKS5, а HTTP-прокси нужен для
// браузеров/утилит, которые умеют только `-x http://…`.
//
// Поддерживается ровно две формы запроса, которых достаточно реальным клиентам:
//
//	CONNECT host:443 HTTP/1.1   — TLS и вообще любой TCP (splice через туннель)
//	GET http://host/path HTTP/1.1 — обычный HTTP (absolute-form, RFC 7230 §5.3)
//
// https:// в absolute-form не поддерживается: клиент обязан сделать CONNECT,
// иначе сертификаты не сойдутся. Соединение обслуживает один запрос и
// закрывается (Connection: close) — прокси не кэширует и не мультиплексирует.

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type httpConfig struct {
	Enabled bool   `json:"enabled"`
	Listen  string `json:"listen"`
}

type HTTPStatus struct {
	State     string `json:"state"`
	Listen    string `json:"listen,omitempty"`
	Port      int    `json:"port,omitempty"`
	Active    int64  `json:"active"`
	Total     uint64 `json:"total"`
	BytesUp   uint64 `json:"bytes_up"`
	BytesDown uint64 `json:"bytes_down"`
	Denied    uint64 `json:"denied"`
	Error     string `json:"error,omitempty"`
}

type httpProxyServer struct {
	name  string
	ln    net.Listener
	dial  dialFunc
	user  string
	pass  string
	allow []*net.IPNet
	logf  func(string, ...any)
	stats socksStats

	closed atomic.Bool
	wg     sync.WaitGroup
}

func newHTTPProxyServer(name, listen string, allow []*net.IPNet, user, pass string,
	dial dialFunc, logf func(string, ...any)) (*httpProxyServer, error) {

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	s := &httpProxyServer{name: name, ln: ln, dial: dial, user: user, pass: pass,
		allow: allow, logf: logf}
	go s.serve()
	return s, nil
}

func (s *httpProxyServer) Port() int {
	if a, ok := s.ln.Addr().(*net.TCPAddr); ok {
		return a.Port
	}
	return 0
}

func (s *httpProxyServer) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	err := s.ln.Close()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	return err
}

func (s *httpProxyServer) serve() {
	var backoff time.Duration
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if s.closed.Load() {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			backoff *= 2
			if backoff == 0 {
				backoff = 100 * time.Millisecond
			}
			if backoff > 5*time.Second {
				backoff = 5 * time.Second
			}
			s.logf("%s: accept: %v (retry in %s)", s.name, err, backoff)
			time.Sleep(backoff)
			continue
		}
		backoff = 0
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handle(c)
		}()
	}
}

func (s *httpProxyServer) handle(c net.Conn) {
	defer c.Close()
	s.stats.active.Add(1)
	s.stats.total.Add(1)
	defer s.stats.active.Add(-1)

	if !clientAllowedBy(s.allow, c.RemoteAddr()) {
		s.stats.denied.Add(1)
		s.logf("%s: %s отклонён (вне allow-list)", s.name, c.RemoteAddr())
		writeProxyError(c, http.StatusForbidden, "client is not in the allow-list")
		return
	}

	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	br := bufio.NewReader(c)

	req, err := http.ReadRequest(br)
	if err != nil {
		if !errors.Is(err, io.EOF) {
			s.logf("%s: %s: %v", s.name, c.RemoteAddr(), err)
		}
		return
	}
	if !s.authorized(req) {
		writeProxyAuthRequired(c)
		s.logf("%s: %s: 407 (неверный proxy-auth)", s.name, c.RemoteAddr())
		return
	}

	if req.Method == http.MethodConnect {
		s.handleConnect(c, br, req)
		return
	}
	s.handleForward(c, req)
}

func (s *httpProxyServer) authorized(req *http.Request) bool {
	if s.user == "" {
		return true
	}
	h := req.Header.Get("Proxy-Authorization")
	if h == "" {
		return false
	}
	const prefix = "Basic "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(h[len(prefix):]))
	if err != nil {
		return false
	}
	u, p, ok := strings.Cut(string(raw), ":")
	if !ok {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(u), []byte(s.user)) != 1 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(p), []byte(s.pass)) == 1
}

func (s *httpProxyServer) handleConnect(c net.Conn, br *bufio.Reader, req *http.Request) {
	target := req.Host
	if target == "" {
		target = req.URL.Host
	}
	if target == "" {
		writeProxyError(c, http.StatusBadRequest, "CONNECT without target")
		return
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "443")
	}
	if err := guardLocalTarget(c.RemoteAddr(), target); err != nil {
		s.stats.denied.Add(1)
		s.logf("%s: %s: CONNECT %s отклонён: %v", s.name, c.RemoteAddr(), target, err)
		writeProxyError(c, http.StatusForbidden, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	up, err := s.dial(ctx, "tcp", target)
	cancel()
	if err != nil {
		s.logf("%s: %s -> %s: %v", s.name, c.RemoteAddr(), target, err)
		writeProxyError(c, http.StatusBadGateway, err.Error())
		return
	}
	defer up.Close()

	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	s.logf("%s: CONNECT %s -> %s", s.name, c.RemoteAddr(), target)
	relay(c, br, up, &s.stats)
}

func (s *httpProxyServer) handleForward(c net.Conn, req *http.Request) {
	if !req.URL.IsAbs() {
		writeProxyError(c, http.StatusBadRequest,
			"absolute URI required: настройте клиент как HTTP-прокси")
		return
	}
	if strings.EqualFold(req.URL.Scheme, "https") {
		writeProxyError(c, http.StatusBadRequest, "https requires CONNECT")
		return
	}
	if req.URL.Scheme != "http" {
		writeProxyError(c, http.StatusBadRequest, "unsupported scheme "+req.URL.Scheme)
		return
	}

	host := req.URL.Hostname()
	port := req.URL.Port()
	if port == "" {
		port = "80"
	}
	target := net.JoinHostPort(host, port)

	if err := guardLocalTarget(c.RemoteAddr(), target); err != nil {
		s.stats.denied.Add(1)
		s.logf("%s: %s: %s отклонён: %v", s.name, c.RemoteAddr(), target, err)
		writeProxyError(c, http.StatusForbidden, err.Error())
		return
	}

	// В origin-form запрос уходит без схемы и хоста; тело (если есть) rsync'а
	// не касается — req.Write сам разберётся с Content-Length/chunked.
	req.RequestURI = ""
	req.URL.Scheme = ""
	req.URL.Host = ""
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Proxy-Authorization")
	req.Header.Set("Connection", "close")
	req.Close = true

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	up, err := s.dial(ctx, "tcp", target)
	cancel()
	if err != nil {
		s.logf("%s: %s -> %s: %v", s.name, c.RemoteAddr(), target, err)
		writeProxyError(c, http.StatusBadGateway, err.Error())
		return
	}
	defer up.Close()

	_ = c.SetDeadline(time.Now().Add(2 * time.Minute))
	if err := req.Write(&countWriter{w: up, n: &s.stats.bytesUp}); err != nil {
		s.logf("%s: %s -> %s: запрос: %v", s.name, c.RemoteAddr(), target, err)
		writeProxyError(c, http.StatusBadGateway, err.Error())
		return
	}

	resp, err := http.ReadResponse(bufio.NewReader(up), req)
	if err != nil {
		s.logf("%s: %s -> %s: ответ: %v", s.name, c.RemoteAddr(), target, err)
		writeProxyError(c, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()

	if err := resp.Write(&countWriter{w: c, n: &s.stats.bytesDown}); err != nil {
		s.logf("%s: %s -> %s: отдача: %v", s.name, c.RemoteAddr(), target, err)
		return
	}
	s.logf("%s: %s %s -> %s %d", s.name, req.Method, c.RemoteAddr(), target, resp.StatusCode)
}

func writeProxyError(w io.Writer, code int, msg string) {
	body := msg + "\n"
	_, _ = fmt.Fprintf(w, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\n"+
		"Content-Length: %d\r\nConnection: close\r\n\r\n%s",
		code, http.StatusText(code), len(body), body)
}

func writeProxyAuthRequired(w io.Writer) {
	body := "proxy authentication required\n"
	_, _ = fmt.Fprintf(w, "HTTP/1.1 407 Proxy Authentication Required\r\n"+
		"Proxy-Authenticate: Basic realm=\"pixie\"\r\n"+
		"Content-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\n"+
		"Connection: close\r\n\r\n%s", len(body), body)
}

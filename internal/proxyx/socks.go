package proxyx

// socks.go — SOCKS5 (RFC 1928) with optional username/password auth
// (RFC 1929). CONNECT only: that is all a local SOCKS endpoint needs, and
// BIND/UDP ASSOCIATE are answered with the proper "command not supported"
// reply instead of silently hanging.
//
// The dial target is a parameter, so the same server works behind an SSH
// tunnel, behind the in-process WireGuard (WARP) netstack, or directly.

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	socksVer = 0x05

	socksAuthNone     = 0x00
	socksAuthUserPass = 0x02
	socksAuthReject   = 0xff

	socksCmdConnect = 0x01

	socksAtypIPv4   = 0x01
	socksAtypDomain = 0x03
	socksAtypIPv6   = 0x04

	socksRepOK             = 0x00
	socksRepFailure        = 0x01
	socksRepNotAllowed     = 0x02
	socksRepNetUnreachable = 0x03
	socksRepHostUnreach    = 0x04
	socksRepRefused        = 0x05
	socksRepCmdUnsupported = 0x07
	socksRepAtypBad        = 0x08
)

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

type socksStats struct {
	active    atomic.Int64
	total     atomic.Uint64
	bytesUp   atomic.Uint64 // client -> target
	bytesDown atomic.Uint64 // target -> client
	denied    atomic.Uint64
}

type socksServer struct {
	name  string
	ln    net.Listener
	dial  dialFunc
	user  string
	pass  string
	allow []*net.IPNet
	logf  func(format string, args ...any)
	stats socksStats

	closed atomic.Bool
	wg     sync.WaitGroup
}

func newSocksServer(name, listen string, allow []*net.IPNet, user, pass string,
	dial dialFunc, logf func(string, ...any)) (*socksServer, error) {

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	s := &socksServer{name: name, ln: ln, dial: dial, user: user, pass: pass,
		allow: allow, logf: logf}
	go s.serve()
	return s, nil
}

func (s *socksServer) Port() int {
	if a, ok := s.ln.Addr().(*net.TCPAddr); ok {
		return a.Port
	}
	return 0
}

func (s *socksServer) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	err := s.ln.Close()
	// Соединения не рвём насильно: клиент доживёт свой запрос, а listener
	// перестанет принимать новые. Ждать не дольше 5 с.
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	return err
}

func (s *socksServer) serve() {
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

func (s *socksServer) clientAllowed(addr net.Addr) bool {
	return clientAllowedBy(s.allow, addr)
}

// clientAllowedBy — общая для SOCKS и HTTP-листенеров проверка allow-list.
func clientAllowedBy(allow []*net.IPNet, addr net.Addr) bool {
	if len(allow) == 0 {
		return true
	}
	var ip net.IP
	switch v := addr.(type) {
	case *net.TCPAddr:
		ip = v.IP
	default:
		host, _, err := net.SplitHostPort(addr.String())
		if err != nil {
			return false
		}
		ip = net.ParseIP(host)
	}
	if ip == nil {
		return false
	}
	// Loopback — это сам телефон: приложения на нём ходят в свой же прокси
	// через 127.0.0.1, и `-allow 192.168.1.0/24` их не покрывает. Allowlist
	// про удалённых клиентов, поэтому петлю пропускаем всегда.
	if ip.IsLoopback() {
		return true
	}
	for _, n := range allow {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func (s *socksServer) handle(c net.Conn) {
	defer c.Close()
	s.stats.active.Add(1)
	s.stats.total.Add(1)
	defer s.stats.active.Add(-1)

	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	br := bufio.NewReader(c)

	if err := s.handshake(br, c); err != nil {
		s.logf("%s: %s: %v", s.name, c.RemoteAddr(), err)
		return
	}

	host, port, err := readRequest(br)
	if err != nil {
		var se *socksError
		if errors.As(err, &se) {
			writeReply(c, se.rep)
		}
		s.logf("%s: %s: %v", s.name, c.RemoteAddr(), err)
		return
	}
	target := net.JoinHostPort(host, strconv.Itoa(int(port)))

	if !s.clientAllowed(c.RemoteAddr()) {
		s.stats.denied.Add(1)
		writeReply(c, socksRepNotAllowed)
		s.logf("%s: %s: %s отклонён (вне allow-list)", s.name, c.RemoteAddr(), target)
		return
	}
	if err := guardLocalTarget(c.RemoteAddr(), target); err != nil {
		s.stats.denied.Add(1)
		writeReply(c, socksRepNotAllowed)
		s.logf("%s: %s: %s отклонён: %v", s.name, c.RemoteAddr(), target, err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	up, err := s.dial(ctx, "tcp", target)
	cancel()
	if err != nil {
		writeReply(c, replyFor(err))
		s.logf("%s: %s -> %s: %v", s.name, c.RemoteAddr(), target, err)
		return
	}
	defer up.Close()

	// bound address в ответе не нужен клиенту для CONNECT: 0.0.0.0:0.
	if err := writeReply(c, socksRepOK); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})

	s.logf("%s: %s -> %s", s.name, c.RemoteAddr(), target)
	relay(c, br, up, &s.stats)
}

func (s *socksServer) handshake(br *bufio.Reader, c net.Conn) error {
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return fmt.Errorf("greeting: %w", err)
	}
	if hdr[0] != socksVer {
		return fmt.Errorf("bad version %d", hdr[0])
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(br, methods); err != nil {
		return fmt.Errorf("methods: %w", err)
	}

	want := byte(socksAuthNone)
	if s.user != "" {
		want = socksAuthUserPass
	}
	ok := false
	for _, m := range methods {
		if m == want {
			ok = true
			break
		}
	}
	if !ok {
		_, _ = c.Write([]byte{socksVer, socksAuthReject})
		return fmt.Errorf("no acceptable auth method (want %#x)", want)
	}
	if _, err := c.Write([]byte{socksVer, want}); err != nil {
		return err
	}
	if want == socksAuthNone {
		return nil
	}

	// RFC 1929: ver=1, ulen, user, plen, pass
	var a [2]byte
	if _, err := io.ReadFull(br, a[:]); err != nil {
		return fmt.Errorf("auth header: %w", err)
	}
	if a[0] != 0x01 {
		_, _ = c.Write([]byte{0x01, 0x01})
		return fmt.Errorf("bad auth version %d", a[0])
	}
	u := make([]byte, int(a[1]))
	if _, err := io.ReadFull(br, u); err != nil {
		return fmt.Errorf("auth user: %w", err)
	}
	if _, err := io.ReadFull(br, a[:1]); err != nil {
		return fmt.Errorf("auth plen: %w", err)
	}
	p := make([]byte, int(a[0]))
	if _, err := io.ReadFull(br, p); err != nil {
		return fmt.Errorf("auth pass: %w", err)
	}
	if subtle.ConstantTimeCompare(u, []byte(s.user)) != 1 ||
		subtle.ConstantTimeCompare(p, []byte(s.pass)) != 1 {
		_, _ = c.Write([]byte{0x01, 0x01})
		return fmt.Errorf("bad credentials for user %q", string(u))
	}
	if _, err := c.Write([]byte{0x01, 0x00}); err != nil {
		return err
	}
	return nil
}

type socksError struct {
	rep byte
	msg string
}

func (e *socksError) Error() string { return e.msg }

func readRequest(br *bufio.Reader) (string, uint16, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return "", 0, fmt.Errorf("request: %w", err)
	}
	if hdr[0] != socksVer {
		return "", 0, &socksError{socksRepFailure, "bad request version"}
	}
	if hdr[1] != socksCmdConnect {
		return "", 0, &socksError{socksRepCmdUnsupported,
			fmt.Sprintf("command %d not supported (CONNECT only)", hdr[1])}
	}

	var host string
	switch hdr[3] {
	case socksAtypIPv4:
		var b [4]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return "", 0, err
		}
		host = net.IP(b[:]).String()
	case socksAtypIPv6:
		var b [16]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return "", 0, err
		}
		host = net.IP(b[:]).String()
	case socksAtypDomain:
		n, err := br.ReadByte()
		if err != nil {
			return "", 0, err
		}
		if n == 0 {
			return "", 0, &socksError{socksRepFailure, "empty domain"}
		}
		b := make([]byte, int(n))
		if _, err := io.ReadFull(br, b); err != nil {
			return "", 0, err
		}
		host = string(b)
	default:
		return "", 0, &socksError{socksRepAtypBad,
			fmt.Sprintf("address type %d not supported", hdr[3])}
	}

	var p [2]byte
	if _, err := io.ReadFull(br, p[:]); err != nil {
		return "", 0, err
	}
	return host, binary.BigEndian.Uint16(p[:]), nil
}

func writeReply(w io.Writer, rep byte) error {
	// VER REP RSV ATYP BND.ADDR BND.PORT
	_, err := w.Write([]byte{socksVer, rep, 0x00, socksAtypIPv4, 0, 0, 0, 0, 0, 0})
	return err
}

func replyFor(err error) byte {
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return socksRepRefused
	case errors.Is(err, syscall.EHOSTUNREACH):
		return socksRepHostUnreach
	case errors.Is(err, syscall.ENETUNREACH):
		return socksRepNetUnreachable
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return socksRepHostUnreach
	}
	// Контекст истёк — тоже «хост недоступен»: клиенту это важнее, чем
	// внутренняя причина.
	if errors.Is(err, context.DeadlineExceeded) {
		return socksRepHostUnreach
	}
	return socksRepFailure
}

// relay копирует байты в обе стороны. br нужен, потому что после handshake в
// буфере уже могут лежать данные клиента (некоторые клиенты шлют их сразу).
func relay(client net.Conn, br *bufio.Reader, target net.Conn, st *socksStats) {
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		n, _ := io.Copy(&countWriter{w: target, n: &st.bytesUp}, br)
		_ = n
		closeWrite(target)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&countWriter{w: client, n: &st.bytesDown}, target)
		closeWrite(client)
	}()
	wg.Wait()
}

func closeWrite(c net.Conn) {
	type cw interface{ CloseWrite() error }
	if v, ok := c.(cw); ok {
		_ = v.CloseWrite()
	}
}

type countWriter struct {
	w io.Writer
	n *atomic.Uint64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(uint64(n))
	return n, err
}

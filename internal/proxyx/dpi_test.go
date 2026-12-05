package proxyx

// dpi_test.go — проверка разбора ClientHello и нарезки первого Write.
// ClientHello берётся настоящий: его генерирует crypto/tls, а не тестовый
// шаблон, поэтому тест ловит и изменения формата в Go.

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// realClientHello перехватывает первую TLS-запись от crypto/tls.
func realClientHello(t *testing.T, sni string) []byte {
	t.Helper()
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close()

	go func() {
		// Handshake блокируется на чтении: серверную сторону мы не ведём.
		_ = tls.Client(cli, &tls.Config{ServerName: sni}).Handshake()
	}()

	_ = srv.SetDeadline(time.Now().Add(5 * time.Second))
	hdr := make([]byte, 5)
	if _, err := io.ReadFull(srv, hdr); err != nil {
		t.Fatalf("чтение заголовка записи: %v", err)
	}
	if hdr[0] != 0x16 {
		t.Fatalf("это не handshake-запись: %#x", hdr[0])
	}
	body := make([]byte, int(hdr[3])<<8|int(hdr[4]))
	if _, err := io.ReadFull(srv, body); err != nil {
		t.Fatalf("чтение тела записи: %v", err)
	}
	return append(hdr, body...)
}

func TestClientHelloSNI(t *testing.T) {
	const sni = "www.cloudflare.com"
	hello := realClientHello(t, sni)
	start, end, ok := clientHelloSNI(hello)
	if !ok {
		t.Fatal("SNI не найден в настоящем ClientHello")
	}
	if got := string(hello[start:end]); got != sni {
		t.Fatalf("SNI = %q, ожидался %q", got, sni)
	}
}

func TestClientHelloCuts(t *testing.T) {
	const sni = "www.cloudflare.com"
	hello := realClientHello(t, sni)

	cuts := clientHelloCuts(hello, dpiConfig{Mode: "split", Pieces: 2})
	if len(cuts) != 2 {
		t.Fatalf("точек разреза %d, ожидалось 2: %v", len(cuts), cuts)
	}
	start, end, _ := clientHelloSNI(hello)
	if cuts[0] != start {
		t.Fatalf("первый разрез %d, ожидался %d (начало SNI)", cuts[0], start)
	}
	if cuts[1] <= start || cuts[1] >= end {
		t.Fatalf("второй разрез %d должен быть внутри имени [%d,%d)", cuts[1], start, end)
	}

	// Выключенный режим ничего не режет.
	if got := clientHelloCuts(hello, dpiConfig{}); got != nil {
		t.Fatalf("при выключенном режиме разрез %v", got)
	}

	// Фиксированное смещение.
	fixed := clientHelloCuts(hello, dpiConfig{Mode: "split", At: "fixed", Offset: 10})
	if len(fixed) != 1 || fixed[0] != 10 {
		t.Fatalf("фиксированный разрез %v", fixed)
	}

	// Больше сегментов — больше точек, и все внутри записи.
	more := clientHelloCuts(hello, dpiConfig{Mode: "split", Pieces: 3})
	if len(more) < 3 {
		t.Fatalf("ожидалось не меньше 3 точек, получено %v", more)
	}
	for _, c := range more {
		if c <= 0 || c >= len(hello) {
			t.Fatalf("точка разреза %d вне записи (0..%d)", c, len(hello))
		}
	}
}

// recConn запоминает всё, что в него писали, и ничего не читает.
type recConn struct {
	net.Conn
	writes [][]byte
}

func (c *recConn) Write(b []byte) (int, error) {
	c.writes = append(c.writes, append([]byte(nil), b...))
	return len(b), nil
}

func (c *recConn) Read([]byte) (int, error) { select {} }

func TestFragConnSplitsFirstWriteOnly(t *testing.T) {
	const sni = "www.cloudflare.com"
	hello := realClientHello(t, sni)

	rec := &recConn{}
	c := wrapDPI(rec, dpiConfig{Mode: "split", Pieces: 2})
	if _, err := c.Write(hello); err != nil {
		t.Fatalf("первый Write: %v", err)
	}
	if len(rec.writes) != 3 {
		t.Fatalf("сегментов %d, ожидалось 3", len(rec.writes))
	}
	if !bytes.Equal(bytes.Join(rec.writes, nil), hello) {
		t.Fatal("сегменты не склеиваются в исходный ClientHello")
	}
	start, _, _ := clientHelloSNI(hello)
	if len(rec.writes[0]) != start {
		t.Fatalf("первый сегмент %d байт, ожидалось %d (до SNI)", len(rec.writes[0]), start)
	}
	// В первом сегменте полного имени быть не должно.
	if strings.Contains(string(rec.writes[0]), sni) {
		t.Fatal("имя SNI целиком попало в первый сегмент")
	}

	// Второй Write уже не режется.
	if _, err := c.Write([]byte("payload")); err != nil {
		t.Fatalf("второй Write: %v", err)
	}
	if len(rec.writes) != 4 {
		t.Fatalf("сегментов после второго Write %d, ожидалось 4", len(rec.writes))
	}
}

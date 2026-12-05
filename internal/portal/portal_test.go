package portal

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestParseURL — ссылка вынимается из баннера pinggy и общего текста.
func TestParseURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"You are not authenticated.\nhttp://abc123.a.pinggy.link", "http://abc123.a.pinggy.link"},
		{"https://xyz-9.a.pinggy.link/path?x=1 заходите", "https://xyz-9.a.pinggy.link/path?x=1"},
		{"no url here", ""},
		{"https://example.com:8443/x", "https://example.com:8443/x"},
		// TCP-режим (pinggy user=tcp): tcp://host:port — адрес туннеля, а
		// служебный dashboard не должен попадать в результат
		{"...dashboard.pinggy.io\ntcp://ppxov-2a09-bac5.run.pinggy-free.link:35283",
			"tcp://ppxov-2a09-bac5.run.pinggy-free.link:35283"},
		{"tcp://host.example.net:20022", "tcp://host.example.net:20022"},
	}
	for _, c := range cases {
		if got := ParseURL(c.in); got != c.want {
			t.Errorf("ParseURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestValidate — key_file обязателен, forwards не пустые, rotate по умолчанию.
func TestValidate(t *testing.T) {
	base := Config{Enabled: true, Host: "a.pinggy.io", Port: 443,
		Forwards: []Forward{{Local: "127.0.0.1:8090"}}}
	c := base
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "key_file") {
		t.Fatalf("ожидали ошибку про key_file, получили %v", err)
	}
	c = base
	c.KeyFile = "/tmp/key"
	c.Forwards = nil
	if err := c.Validate(); err == nil {
		t.Fatal("пустые forwards должны отклоняться")
	}
	c = base
	c.KeyFile = "/tmp/key"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.RotateMinutes != 120 {
		t.Fatalf("rotate по умолчанию = %d, ждали 120", c.RotateMinutes)
	}
}

// TestProxyAddr — выбор endpoint sshtun/warp/direct/socks5.
func TestProxyAddr(t *testing.T) {
	cases := []struct {
		via    string
		addr   string
		direct bool
	}{
		{"", "", true},
		{"direct", "", true},
		{"warp", "127.0.0.1:1082", false},
		{"sshtun", "127.0.0.1:1081", false},
		{"Sshtun", "127.0.0.1:1081", false},
		{"socks5://10.0.0.1:9999", "10.0.0.1:9999", false},
	}
	for _, c := range cases {
		cfg := Config{Via: c.via}
		addr, direct, err := cfg.ProxyAddr()
		if err != nil {
			t.Fatalf("via %q: %v", c.via, err)
		}
		if addr != c.addr || direct != c.direct {
			t.Fatalf("via %q: addr=%q direct=%v, ждали %q %v", c.via, addr, direct, c.addr, c.direct)
		}
	}
	if _, _, err := (&Config{Via: "garbage"}).ProxyAddr(); err == nil {
		t.Fatal("мусор в via должен отклоняться")
	}
}

// TestSocksDial — клиент SOCKS5 против заглушки: приветствие, CONNECT,
// ответ и проброс байтов до цели.
func TestSocksDial(t *testing.T) {
	// цель — эхо-сервер
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		c, err := echo.Accept()
		if err != nil {
			return
		}
		io.Copy(c, c)
		c.Close()
	}()

	// SOCKS5-заглушка: без авторизации, CONNECT на 127.0.0.1:port цели
	socks, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socks.Close()
	go func() {
		c, err := socks.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		greet := make([]byte, 3)
		if _, err := io.ReadFull(c, greet); err != nil {
			return
		}
		c.Write([]byte{0x05, 0x00})
		head := make([]byte, 4)
		if _, err := io.ReadFull(c, head); err != nil {
			return
		}
		host := make([]byte, 4)
		io.ReadFull(c, host)
		port := make([]byte, 2)
		io.ReadFull(c, port)
		c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
		io.Copy(c, c)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	target := echo.Addr().String()
	conn, err := socksDial(ctx, socks.Addr().String(), "", "", target)
	if err != nil {
		t.Fatalf("socksDial: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "ping" {
		t.Fatalf("эхо вернуло %q", buf)
	}
}

// TestLoad — конфиг читается с диска.
func TestLoad(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "portal.json")
	os.WriteFile(p, []byte(`{"enabled":true,"host":"a.pinggy.io","port":443,
		"key_file":"/k","via":"warp","forwards":[{"local":"127.0.0.1:8090"}]}`), 0o600)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Host != "a.pinggy.io" || c.Via != "warp" || len(c.Forwards) != 1 {
		t.Fatalf("разобрано не то: %+v", c)
	}
}

// TestValidateAuthSocks — внешний SOCKS5 с паролем: только петля и только
// с непустыми user/pass, иначе конфиг не должен применяться.
func TestValidateAuthSocks(t *testing.T) {
	base := Config{Enabled: true, Host: "a.pinggy.io", Port: 443, KeyFile: "/k",
		Forwards: []Forward{{Local: "127.0.0.1:1085"}}}
	c := base
	c.AuthListen = "0.0.0.0:1085"
	c.AuthUser, c.AuthPass = "u", "p"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "только петля") {
		t.Fatalf("наружу слушать нельзя: %v", err)
	}
	c = base
	c.AuthListen = "127.0.0.1:1085"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "auth_user") {
		t.Fatalf("без пароля публиковать нельзя: %v", err)
	}
	c.AuthUser = "u"
	c.AuthPass = "p"
	if err := c.Validate(); err != nil {
		t.Fatalf("петля + пароль должны проходить: %v", err)
	}
}

// TestAuthSocksServer — локальный SOCKS5 с авторизацией: без пароля и с
// неверным паролем не пускает, с верным — CONNECT и проброс байтов.
func TestAuthSocksServer(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				_, _ = io.Copy(c, c)
				c.Close()
			}(c)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := Config{AuthListen: "127.0.0.1:0", AuthUser: "u", AuthPass: "p"}
	r := &Runner{logf: func(string, ...any) {}}
	ln, err := r.serveAuthSocks(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().String()

	// без авторизации сервер обязан отказать
	noAuth, err := socksDial(ctx, addr, "", "", echo.Addr().String())
	if err == nil {
		noAuth.Close()
		t.Fatal("SOCKS5 без пароля не должен пускать")
	}

	// неверный пароль
	bad, err := socksDial(ctx, addr, "u", "wrong", echo.Addr().String())
	if err == nil {
		bad.Close()
		t.Fatal("неверный пароль не должен пускать")
	}

	// верный пароль: эхо до цели
	conn, err := socksDial(ctx, addr, "u", "p", echo.Addr().String())
	if err != nil {
		t.Fatalf("socksDial с паролем: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "ping" {
		t.Fatalf("эхо вернуло %q", buf)
	}
}

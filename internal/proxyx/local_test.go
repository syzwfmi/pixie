package proxyx

import (
	"errors"
	"net"
	"testing"
)

// Адреса самого телефона обязаны идти мимо туннеля, остальные — нет.
// Иначе системный прокси на pixie ломает доступ к собственной панели.
func TestIsLocalTarget(t *testing.T) {
	local := []string{
		"127.0.0.1:8081",
		"[::1]:8081",
		"localhost:8081",
		"LOCALHOST:80",
		"127.0.0.1",
	}
	for _, addr := range local {
		if !isLocalTarget(addr) {
			t.Errorf("%q должен считаться локальным", addr)
		}
	}

	remote := []string{
		"1.1.1.1:443",
		"8.8.8.8:53",
		"example.com:443",
		"ssh-fr.hostip.co:22",
		"[2606:4700:4700::1111]:443",
	}
	for _, addr := range remote {
		if isLocalTarget(addr) {
			t.Errorf("%q не должен считаться локальным", addr)
		}
	}
}

// Свои интерфейсные адреса тоже локальные — именно на них приходит браузер.
func TestIsLocalTargetOwnInterface(t *testing.T) {
	ips, _ := localAddrSet()
	if len(ips) == 0 {
		t.Fatal("не удалось получить адреса интерфейсов")
	}
	for ip := range ips {
		addr := ip.String() + ":8081"
		if ip.Is6() {
			addr = "[" + ip.String() + "]:8081"
		}
		if !isLocalTarget(addr) {
			t.Errorf("свой адрес %q должен считаться локальным", addr)
		}
	}
}

// Открытый прокси не должен работать входом в панель/vault: локальные адреса
// разрешены только клиентам с петли, всё остальное — отказ.
func TestGuardLocalTarget(t *testing.T) {
	loopback := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 50000}
	loopback6 := &net.TCPAddr{IP: net.ParseIP("::1"), Port: 50000}
	lan := &net.TCPAddr{IP: net.ParseIP("192.168.1.50"), Port: 50000}
	ext := &net.TCPAddr{IP: net.ParseIP("8.8.8.8"), Port: 50000}

	cases := []struct {
		name   string
		client net.Addr
		target string
		deny   bool
	}{
		{"петля → панель", loopback, "127.0.0.1:8081", false},
		{"петля → vault", loopback6, "127.0.0.1:8090", false},
		{"петля → localhost", loopback, "localhost:8081", false},
		{"петля → интернет", loopback, "1.1.1.1:443", false},
		{"lan → панель", lan, "127.0.0.1:8081", true},
		{"lan → vault", lan, "127.0.0.1:8090", true},
		{"внешний → панель", ext, "127.0.0.1:8081", true},
		{"внешний → vault", ext, "127.0.0.1:8090", true},
		{"lan → интернет", lan, "example.com:443", false},
		{"внешний → интернет", ext, "1.1.1.1:443", false},
	}
	for _, c := range cases {
		err := guardLocalTarget(c.client, c.target)
		if c.deny && !errors.Is(err, ErrLocalTargetForbidden) {
			t.Errorf("%s: ожидался отказ, got %v", c.name, err)
		}
		if !c.deny && err != nil {
			t.Errorf("%s: неожиданный отказ: %v", c.name, err)
		}
	}
}

func TestClientIsLoopback(t *testing.T) {
	if !clientIsLoopback(&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1}) {
		t.Error("127.0.0.1 не распознан")
	}
	if !clientIsLoopback(&net.TCPAddr{IP: net.ParseIP("::1"), Port: 1}) {
		t.Error("::1 не распознан")
	}
	if clientIsLoopback(&net.TCPAddr{IP: net.ParseIP("192.168.1.50"), Port: 1}) {
		t.Error("LAN-адрес принят за петлю")
	}
	if clientIsLoopback(nil) {
		t.Error("nil принят за петлю")
	}
}

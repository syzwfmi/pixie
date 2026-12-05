package proxyx

// Проверка гипотезы о регистрации: ключ в аккаунте должен уходить в формате
// несжатого EC-поинта (0x04||X||Y), иначе Cloudflare не может проверить
// клиентский сертификат и отвечает TLS-алертом "unknown certificate".
//
//	$env:PIXIE_SOCKS="192.168.1.10:1081"; go test -run TestLiveRegister -v ./internal/proxyx

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

// mustAccountJSON сериализует аккаунт в тот же JSON, что печатает usque, —
// именно в таком виде его принимает masqueConfig.Account.
func mustAccountJSON(t *testing.T, acc *masqueAccount) string {
	t.Helper()
	b, err := json.Marshal(acc)
	if err != nil {
		t.Fatalf("аккаунт в JSON: %v", err)
	}
	return string(b)
}

// forwardTo поднимает локальный TCP-форвардер на петлю: socksConnect устроен
// так, что всегда дозванивается до 127.0.0.1:<порт из listen>, поэтому тест с
// Windows не может обратиться к туннелю на телефоне напрямую. Форвардер
// сохраняет продовый путь нетронутым.
func forwardTo(t *testing.T, target string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("форвардер: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				u, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer u.Close()
				go io.Copy(u, c)
				io.Copy(c, u)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestLiveRegister(t *testing.T) {
	socks := os.Getenv("PIXIE_SOCKS")
	if socks == "" {
		t.Skip("PIXIE_SOCKS не задан")
	}
	user, pass := os.Getenv("PIXIE_SOCKS_USER"), os.Getenv("PIXIE_SOCKS_PASS")
	socks = forwardTo(t, socks)

	acc, err := RegisterMasqueAccountVia("pixie-test", socks, user, pass)
	if err != nil {
		t.Fatalf("регистрация: %v", err)
	}
	t.Logf("аккаунт %s, ipv4 %s, endpoint %s/%s", acc.ID, acc.IPv4, acc.EndpointV4, acc.EndpointH2V4)

	raw := mustAccountJSON(t, acc)
	mc := masqueConfig{Account: raw, SNI: DefaultMasqueSNI, Protocol: "h2", Endpoint: "162.159.198.3:443"}
	tun, err := newMasqueTunnel(warpConfig{Mode: "masque", Masque: mc}, func(f string, a ...any) { t.Logf("  log: "+f, a...) })
	if err != nil {
		t.Fatalf("туннель: %v", err)
	}
	defer tun.Close()

	for i := 0; i < 60; i++ {
		if tun.Stats().State == "tunnel" {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			c, derr := tun.DialContext(ctx, "tcp", "1.1.1.1:443")
			cancel()
			if derr != nil {
				t.Fatalf("диал: %v", derr)
			}
			c.Close()
			t.Logf("УСПЕХ: туннель через %s, TCP проходит", tun.Stats().Endpoint)
			os.WriteFile(os.Getenv("PIXIE_OUT"), []byte(raw), 0o600)
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("туннель не поднялся: %+v", tun.Stats())
}


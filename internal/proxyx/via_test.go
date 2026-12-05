package proxyx

import "testing"

func TestSSHVia(t *testing.T) {
	cases := []struct {
		in     string
		addr   string
		direct bool
		fail   bool
	}{
		{"", "", true, false},
		{"direct", "", true, false},
		{"none", "", true, false},
		{"  Warp ", warpSocksAddr, false, false},
		{"warp", warpSocksAddr, false, false},
		{"10.0.0.1:1080", "10.0.0.1:1080", false, false},
		{"socks5://10.0.0.1:1080", "10.0.0.1:1080", false, false},
		{"[::1]:1080", "[::1]:1080", false, false},
		{"127.0.0.1", "", false, true},
		{"мусор", "", false, true},
	}
	for _, c := range cases {
		addr, direct, err := sshVia(c.in)
		if c.fail {
			if err == nil {
				t.Errorf("sshVia(%q): ожидалась ошибка, получено %q/%v", c.in, addr, direct)
			}
			continue
		}
		if err != nil {
			t.Errorf("sshVia(%q): неожиданная ошибка: %v", c.in, err)
			continue
		}
		if addr != c.addr || direct != c.direct {
			t.Errorf("sshVia(%q) = %q, direct=%v; ожидалось %q, direct=%v",
				c.in, addr, direct, c.addr, c.direct)
		}
	}
}

// TestSSHViaWarpIsLoopback — "warp" обязан указывать на петлю: прокси-листенер
// WARP живёт на самом телефоне, и allowlist всегда пропускает loopback.
func TestSSHViaWarpIsLoopback(t *testing.T) {
	addr, direct, err := sshVia("warp")
	if err != nil || direct {
		t.Fatalf("sshVia(warp) = %q, direct=%v, err=%v", addr, direct, err)
	}
	if addr != "127.0.0.1:1082" {
		t.Fatalf("warp развернулся в %q, ожидался 127.0.0.1:1082", addr)
	}
}

package proxyx

// Временный живой тест: поднимает MASQUE-туннель на заданном эндпоинте и
// проверяет, что через него проходит настоящий TCP.
//
//	$env:PIXIE_ACCOUNT_FILE="...\warpp.json"; go test -run TestLiveMasque -v ./internal/proxyx

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestLiveMasque(t *testing.T) {
	path := os.Getenv("PIXIE_ACCOUNT_FILE")
	if path == "" {
		t.Skip("PIXIE_ACCOUNT_FILE не задан")
	}
	ep := os.Getenv("PIXIE_ENDPOINT")
	proto := os.Getenv("PIXIE_PROTO")
	if proto == "" {
		proto = "h2"
	}
	if ep == "" {
		ep = "162.159.197.2:443"
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		Warp struct {
			Masque masqueConfig `json:"masque"`
		} `json:"warp"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	mc := w.Warp.Masque
	mc.Protocol = proto
	mc.Endpoint = ep
	cfg := warpConfig{Mode: "masque", Masque: mc}

	tun, err := newMasqueTunnel(cfg, func(f string, a ...any) { fmt.Printf("  log: "+f+"\n", a...) })
	if err != nil {
		t.Fatalf("туннель не создан: %v", err)
	}
	defer tun.Close()

	deadline := time.Now().Add(70 * time.Second)
	for time.Now().Before(deadline) {
		st := tun.Stats()
		if st.State == "tunnel" {
			t.Logf("туннель поднят через %s (%s) за %.1fs", st.Endpoint, st.Method, time.Since(deadline.Add(-70*time.Second)).Seconds())
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			start := time.Now()
			c, derr := tun.DialContext(ctx, "tcp", "1.1.1.1:443")
			cancel()
			if derr != nil {
				t.Fatalf("диал через туннель: %v", derr)
			}
			c.Close()
			t.Logf("TCP через туннель: %v", time.Since(start))
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("туннель не поднялся, состояние: %+v", tun.Stats())
}

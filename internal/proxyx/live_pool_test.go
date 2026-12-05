package proxyx

// live_pool_test.go — живая проверка чекера: перебирает пул эндпоинтов
// настоящим аккаунтом и печатает таблицу. Нужен доступ в сеть и файл
// конфига:
//
//	$env:PIXIE_ACCOUNT_FILE="...\warpp.json"; go test -run TestLiveEndpointProbe -v ./internal/proxyx

import (
	"encoding/json"
	"os"
	"testing"
)

func TestLiveEndpointProbe(t *testing.T) {
	path := os.Getenv("PIXIE_ACCOUNT_FILE")
	if path == "" {
		t.Skip("PIXIE_ACCOUNT_FILE не задан")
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
	if mc.Protocol == "" {
		mc.Protocol = "h2"
	}

	res, err := ProbeWarp(mc, func(f string, a ...any) { t.Logf("  log: "+f, a...) })
	if err != nil {
		t.Fatalf("чекер: %v", err)
	}
	for _, r := range res {
		t.Logf("%s", r)
	}
	if countOK(res) == 0 {
		t.Fatal("ни один эндпоинт не поднялся")
	}
}

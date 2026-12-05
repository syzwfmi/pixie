package portal

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	"golang.org/x/crypto/ssh"
)

// TestHostKeyCallbackPin — host_key в portal.json включает проверку ключа
// провайдера (S-8); пустое поле сохраняет прежнее поведение.
func TestHostKeyCallbackPin(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	fp := ssh.FingerprintSHA256(key)

	if err := (Config{HostKey: fp}).hostKeyCallback()("host:443", nil, key); err != nil {
		t.Fatalf("свой отпечаток отвергнут: %v", err)
	}
	if err := (Config{HostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}).
		hostKeyCallback()("host:443", nil, key); err == nil {
		t.Fatal("чужой отпечаток принят")
	}
	if err := (Config{}).hostKeyCallback()("host:443", nil, key); err != nil {
		t.Fatalf("пустой host_key должен пропускать: %v", err)
	}
}

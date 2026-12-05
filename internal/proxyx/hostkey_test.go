package proxyx

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	"golang.org/x/crypto/ssh"
)

// TestHostKeyCallbackPin — пин "SHA256:..." (S-8) должен принимать ровно тот
// ключ, чей отпечаток записан, и отвергать любой другой. Отпечаток считается
// своим кодом (sha256 + base64 без padding), поэтому сверяем его с
// эталонным ssh.FingerprintSHA256.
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

	ok := (&sshTunnel{cfg: sshConfig{HostKey: fp}}).hostKeyCallback()
	if err := ok("host:22", nil, key); err != nil {
		t.Fatalf("свой отпечаток отвергнут: %v", err)
	}

	bad := (&sshTunnel{cfg: sshConfig{HostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}).hostKeyCallback()
	if err := bad("host:22", nil, key); err == nil {
		t.Fatal("чужой отпечаток принят")
	}

	// Пустой пин — прежнее поведение (провайдер без гарантий ключа).
	loose := (&sshTunnel{}).hostKeyCallback()
	if err := loose("host:22", nil, key); err != nil {
		t.Fatalf("пустой пин должен пропускать: %v", err)
	}
}

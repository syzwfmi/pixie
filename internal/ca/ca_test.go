package ca

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
)

func TestFromDirs(t *testing.T) {
	dir := t.TempDir()
	// Один настоящий PEM (корень из стандартной библиотеки тестов не взять),
	// поэтому берём сертификат из Go-тестов через tls? Проще: пул должен
	// остаться пустым, если файлы не PEM.
	if err := os.WriteFile(filepath.Join(dir, "1234.0"), []byte("не PEM\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, n := fromDirs([]string{dir})
	if n != 0 || p == nil {
		t.Fatalf("fromDirs = (%v, %d), ждали пустой пул", p, n)
	}
	if _, n := fromDirs([]string{filepath.Join(dir, "нет такого")}); n != 0 {
		t.Fatalf("отсутствующий каталог дал %d сертификатов", n)
	}
}

func TestPoolShape(t *testing.T) {
	// На Windows/Linux системный пул должен вернуться непустым; на Android-раннере
	// теста это неважно — проверяем только отсутствие паники и стабильность.
	p := Pool()
	if p != Pool() {
		t.Fatal("Pool() должен возвращать один и тот же пул")
	}
	_ = x509.NewCertPool()
}

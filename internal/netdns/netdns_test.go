package netdns

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHostPort(t *testing.T) {
	cases := map[string]string{
		"1.1.1.1":              "1.1.1.1:53",
		"1.1.1.1:53":           "1.1.1.1:53",
		"192.168.1.1:5353":     "192.168.1.1:5353",
		"2606:4700::1111":      "[2606:4700::1111]:53",
		"[2606:4700::1111]":    "[2606:4700::1111]:53",
		"[2606:4700::1111]:53": "[2606:4700::1111]:53",
	}
	for in, want := range cases {
		if got := hostPort(in); got != want {
			t.Errorf("hostPort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCandidates(t *testing.T) {
	got := candidates(" 192.168.1.1 , ,1.1.1.1:5353", []string{"1.1.1.1", "8.8.8.8"})
	want := []string{"192.168.1.1:53", "1.1.1.1:5353", "1.1.1.1:53", "8.8.8.8:53"}
	if len(got) != len(want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("candidates = %v, want %v", got, want)
		}
	}
}

func TestCandidatesDedup(t *testing.T) {
	got := candidates("1.1.1.1", []string{"1.1.1.1", "1.1.1.1"})
	if len(got) != 1 {
		t.Fatalf("candidates = %v, want единственный элемент", got)
	}
}

func TestReadResolv(t *testing.T) {
	p := filepath.Join(t.TempDir(), "resolv.conf")
	body := "# comment\n; another\nnameserver 192.168.1.1\nsearch lan\nnameserver 1.1.1.1\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := readResolv(p)
	if len(got) != 2 || got[0] != "192.168.1.1" || got[1] != "1.1.1.1" {
		t.Fatalf("readResolv = %v", got)
	}
	if readResolv(filepath.Join(t.TempDir(), "нет-такого")) != nil {
		t.Fatal("для отсутствующего файла ждали nil")
	}
}

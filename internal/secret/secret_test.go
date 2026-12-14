package secret

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSealOpenRoundTrip(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "k")
	b, err := LoadBox("", keyFile)
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := b.Seal("-----BEGIN OPENSSH PRIVATE KEY-----")
	if strings.Contains(string(sealed), "PRIVATE") {
		t.Fatal("plaintext visible in ciphertext")
	}
	got, err := b.Open(sealed)
	if err != nil || got != "-----BEGIN OPENSSH PRIVATE KEY-----" {
		t.Fatalf("open: %q %v", got, err)
	}
	// Same key file → same key across restarts.
	b2, _ := LoadBox("", keyFile)
	if got, _ := b2.Open(sealed); got == "" {
		t.Fatal("key not persisted")
	}
	// A different key cannot decrypt.
	other, _ := LoadBox("", filepath.Join(t.TempDir(), "k2"))
	if _, err := other.Open(sealed); err == nil {
		t.Fatal("decrypted with the wrong key")
	}
}

func TestTokens(t *testing.T) {
	a, b := NewToken(PrefixAPI), NewToken(PrefixAPI)
	if a == b || !strings.HasPrefix(a, "rmr_") || len(a) < 30 {
		t.Fatalf("weak tokens: %s %s", a, b)
	}
	if Hash(a) == a || Hash(a) != Hash(a) {
		t.Fatal("hash not deterministic / not hashing")
	}
	if _, err := LoadBox("short", ""); err == nil {
		t.Fatal("accepted a short key")
	}
}

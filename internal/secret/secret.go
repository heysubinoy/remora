// Package secret handles credentials at rest (AES-256-GCM) and the opaque
// tokens Remora hands out (only their SHA-256 hash is ever stored).
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Token prefixes make leaked tokens easy to identify and scan for.
const (
	PrefixAPI   = "rmr_" // people and AI agents (API, MCP)
	PrefixAgent = "rma_" // a registered machine's agent
	PrefixJoin  = "rmj_" // one-line machine enrollment
)

// Box encrypts and decrypts small secrets (SSH keys, repo tokens).
type Box struct{ aead cipher.AEAD }

// LoadBox builds a Box from a 32-byte key given as base64 or hex. If key is
// empty, it is read from (or generated into) keyFile with 0600 permissions.
func LoadBox(key, keyFile string) (*Box, error) {
	raw, err := resolveKey(key, keyFile)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

func resolveKey(key, keyFile string) ([]byte, error) {
	if key == "" {
		b, err := os.ReadFile(keyFile)
		switch {
		case err == nil:
			key = strings.TrimSpace(string(b))
		case errors.Is(err, os.ErrNotExist):
			k := make([]byte, 32)
			if _, err := rand.Read(k); err != nil {
				return nil, err
			}
			key = base64.StdEncoding.EncodeToString(k)
			if err := os.MkdirAll(filepath.Dir(keyFile), 0o700); err != nil {
				return nil, err
			}
			if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
				return nil, fmt.Errorf("write secret key: %w", err)
			}
		default:
			return nil, err
		}
	}
	if raw, err := base64.StdEncoding.DecodeString(key); err == nil && len(raw) == 32 {
		return raw, nil
	}
	if raw, err := hex.DecodeString(key); err == nil && len(raw) == 32 {
		return raw, nil
	}
	return nil, errors.New("secret key must be 32 bytes, base64 or hex encoded (generate one with: openssl rand -base64 32)")
}

// Seal encrypts plaintext. Empty input stays empty.
func (b *Box) Seal(plain string) ([]byte, error) {
	if plain == "" {
		return nil, nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, []byte(plain), nil), nil
}

// Open decrypts what Seal produced.
func (b *Box) Open(sealed []byte) (string, error) {
	if len(sealed) == 0 {
		return "", nil
	}
	ns := b.aead.NonceSize()
	if len(sealed) < ns {
		return "", errors.New("ciphertext too short")
	}
	plain, err := b.aead.Open(nil, sealed[:ns], sealed[ns:], nil)
	if err != nil {
		return "", errors.New("cannot decrypt secret — was REMORA_SECRET_KEY changed?")
	}
	return string(plain), nil
}

// NewToken returns a random token with the given prefix.
func NewToken(prefix string) string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// Hash returns the storage hash for a token.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Equal compares two strings in constant time.
func Equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// NewID returns a short random identifier (not a secret).
func NewID() string {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return strings.ToLower(base32Enc(b))
}

const alphabet = "0123456789abcdefghjkmnpqrstvwxyz" // Crockford, no i l o u

func base32Enc(b []byte) string {
	var sb strings.Builder
	var buf uint64
	bits := 0
	for _, c := range b {
		buf = buf<<8 | uint64(c)
		bits += 8
		for bits >= 5 {
			sb.WriteByte(alphabet[(buf>>(bits-5))&31])
			bits -= 5
		}
	}
	if bits > 0 {
		sb.WriteByte(alphabet[(buf<<(5-bits))&31])
	}
	return sb.String()
}

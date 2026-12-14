package runner

import (
	"bytes"
	"io"
	"sort"
	"strings"
	"sync"
)

// Mask is what secret values are replaced with in logs.
const Mask = "***"

// minMaskLen avoids masking trivially short values ("1", "on"), which would
// shred the log while protecting nothing.
const minMaskLen = 4

// Masker replaces secret values in a byte stream before it reaches w.
//
// Output arrives in arbitrary chunks, so a secret can be split across two
// writes. Masker holds back only the shortest tail that could still be the
// start of a secret, and releases it on the next write or Flush.
type Masker struct {
	w       io.Writer
	secrets [][]byte // longest first, so overlapping values mask fully

	mu      sync.Mutex
	pending []byte
}

func NewMasker(w io.Writer, values []string) *Masker {
	m := &Masker{w: w}
	seen := map[string]bool{}
	add := func(v string) {
		if len(v) >= minMaskLen && !seen[v] {
			seen[v] = true
			m.secrets = append(m.secrets, []byte(v))
		}
	}
	for _, v := range values {
		add(v)
		// Multi-line values (keys, certificates) are usually printed a line at a time.
		if strings.Contains(v, "\n") {
			for _, line := range strings.Split(v, "\n") {
				add(strings.TrimSpace(line))
			}
		}
	}
	sort.Slice(m.secrets, func(i, j int) bool { return len(m.secrets[i]) > len(m.secrets[j]) })
	return m
}

func (m *Masker) Write(p []byte) (int, error) {
	if len(m.secrets) == 0 {
		return m.w.Write(p)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	buf := append(m.pending, p...)
	out, rest := m.mask(buf)
	m.pending = append([]byte(nil), rest...)
	if len(out) > 0 {
		if _, err := m.w.Write(out); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Flush releases held-back bytes (end of a step or job).
func (m *Masker) Flush() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.pending) > 0 {
		m.w.Write(m.pending)
		m.pending = nil
	}
}

// mask returns the masked, releasable prefix of buf and the tail to hold.
func (m *Masker) mask(buf []byte) (out, rest []byte) {
	var b bytes.Buffer
	i := 0
	for i < len(buf) {
		hit := 0
		for _, s := range m.secrets {
			if bytes.HasPrefix(buf[i:], s) {
				hit = len(s)
				break
			}
		}
		if hit > 0 {
			b.WriteString(Mask)
			i += hit
			continue
		}
		if m.couldStart(buf[i:]) {
			break // the rest might be the beginning of a secret
		}
		b.WriteByte(buf[i])
		i++
	}
	return b.Bytes(), buf[i:]
}

// couldStart reports whether tail is a proper prefix of some secret.
func (m *Masker) couldStart(tail []byte) bool {
	for _, s := range m.secrets {
		if len(tail) < len(s) && bytes.HasPrefix(s, tail) {
			return true
		}
	}
	return false
}

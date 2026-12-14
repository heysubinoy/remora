package runner

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/heysubinoy/remora/internal/protocol"
)

func TestMaskerSplitWrites(t *testing.T) {
	var out bytes.Buffer
	m := NewMasker(&out, []string{"hunter2-secret", "abc", "line-one\nline-two"})
	// The secret arrives split across three writes, then a short value that
	// is below the masking threshold, then a multi-line secret's lines.
	for _, chunk := range []string{"token=hun", "ter2-se", "cret done abc\n", "key: line-two\n", "hunter"} {
		m.Write([]byte(chunk))
	}
	if strings.Contains(out.String(), "hunter\n") {
		t.Fatal("released a possible secret prefix early")
	}
	m.Flush()
	got := out.String()
	want := "token=*** done abc\nkey: ***\nhunter"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestMaskerOverlapAndPassthrough(t *testing.T) {
	var out bytes.Buffer
	m := NewMasker(&out, []string{"secret", "secret-longer"})
	m.Write([]byte("a secret-longer b secret c"))
	m.Flush()
	if out.String() != "a *** b *** c" {
		t.Fatalf("got %q", out.String())
	}
	out.Reset()
	none := NewMasker(&out, nil)
	none.Write([]byte("plain"))
	if out.String() != "plain" {
		t.Fatal("masker without secrets changed output")
	}
}

func TestExecuteMasksSecretsAndExportsThem(t *testing.T) {
	rep := &fakeRep{cancel: make(chan struct{})}
	a := &protocol.Assignment{JobID: "j4", Pipeline: "p", Steps: []protocol.Step{{Name: "use", Run: "echo \"value is $API_TOKEN\""}},
		Secrets: map[string]string{"API_TOKEN": "s3cr3t-value"}}
	res := Execute(context.Background(), a, &Local{WorkDir: t.TempDir()}, nil, rep)
	if res.Status != "success" {
		t.Fatalf("result = %+v\n%s", res, rep.log.String())
	}
	log := rep.log.String()
	if strings.Contains(log, "s3cr3t-value") || !strings.Contains(log, "value is ***") {
		t.Fatalf("log not masked:\n%s", log)
	}
}

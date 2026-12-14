package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heysubinoy/remora/internal/protocol"
)

func tgz(t *testing.T, files map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestExtractRefusesPathTraversal(t *testing.T) {
	dir := t.TempDir()
	err := ExtractTarGz(bytes.NewReader(tgz(t, map[string]string{"../escape.txt": "x"})), filepath.Join(dir, "ws"))
	if err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("want escape error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); err == nil {
		t.Fatal("file was written outside the workspace")
	}
}

func TestExtractWritesFiles(t *testing.T) {
	dir := t.TempDir()
	if err := ExtractTarGz(bytes.NewReader(tgz(t, map[string]string{"a/b.txt": "hi"})), dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "a", "b.txt"))
	if string(b) != "hi" {
		t.Fatalf("got %q", b)
	}
}

type fakeRep struct {
	mu     sync.Mutex
	log    bytes.Buffer
	steps  []string
	cancel chan struct{}
}

func (f *fakeRep) Log(p []byte) { f.mu.Lock(); f.log.Write(p); f.mu.Unlock() }
func (f *fakeRep) Step(i int, s string, _ *int) {
	f.mu.Lock()
	f.steps = append(f.steps, s)
	f.mu.Unlock()
}
func (f *fakeRep) Cancelled() <-chan struct{} { return f.cancel }

func TestExecuteStopsAtFirstFailure(t *testing.T) {
	rep := &fakeRep{cancel: make(chan struct{})}
	a := &protocol.Assignment{JobID: "j1", Pipeline: "p", Env: map[string]string{"GREETING": "hey"}, Steps: []protocol.Step{
		{Name: "ok", Run: "echo $GREETING"},
		{Name: "boom", Run: "exit 3"},
		{Name: "never", Run: "echo should-not-run"},
	}}
	res := Execute(context.Background(), a, &Local{WorkDir: t.TempDir()}, nil, rep)
	if res.Status != "failed" || res.ExitCode == nil || *res.ExitCode != 3 {
		t.Fatalf("result = %+v", res)
	}
	out := rep.log.String()
	if !strings.Contains(out, "hey") || strings.Contains(out, "should-not-run") {
		t.Errorf("log:\n%s", out)
	}
	if strings.Join(rep.steps, ",") != "running,success,running,failed" {
		t.Errorf("steps = %v", rep.steps)
	}
}

func TestExecuteCancel(t *testing.T) {
	rep := &fakeRep{cancel: make(chan struct{})}
	a := &protocol.Assignment{JobID: "j2", Pipeline: "p", Steps: []protocol.Step{{Name: "slow", Run: "sleep 30"}}}
	go func() { time.Sleep(500 * time.Millisecond); close(rep.cancel) }()
	start := time.Now()
	res := Execute(context.Background(), a, &Local{WorkDir: t.TempDir()}, nil, rep)
	if res.Status != "cancelled" {
		t.Fatalf("status = %s", res.Status)
	}
	if time.Since(start) > 15*time.Second {
		t.Fatalf("cancel took %s", time.Since(start))
	}
}

func TestStepTimeout(t *testing.T) {
	rep := &fakeRep{cancel: make(chan struct{})}
	a := &protocol.Assignment{JobID: "j3", Pipeline: "p", Steps: []protocol.Step{{Name: "slow", Run: "sleep 30", Timeout: 300 * time.Millisecond}}}
	res := Execute(context.Background(), a, &Local{WorkDir: t.TempDir()}, nil, rep)
	if res.Status != "failed" || !strings.Contains(res.Error, "timed out") {
		t.Fatalf("result = %+v", res)
	}
}

func TestShellQuote(t *testing.T) {
	if got := ShellQuote(`it's`); got != `'it'"'"'s'` {
		t.Fatalf("got %s", got)
	}
	if ValidEnvName("A=B") || ValidEnvName("1X") || !ValidEnvName("REMORA_SHA") {
		t.Fatal("env name validation wrong")
	}
}

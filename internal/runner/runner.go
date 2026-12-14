// Package runner executes an assigned job step by step. The same logic backs
// the outbound agent (commands run locally) and the agentless SSH connector
// (commands run over SSH) — only the Shell differs.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heysubinoy/remora/internal/protocol"
)

// StepMarker prefixes a line that starts step N's section of the log. The UI
// splits logs on it; it is invisible in a plain terminal.
const StepMarker = "\x1estep:"

// Reporter sends progress back to the server.
type Reporter interface {
	Log(p []byte)
	Step(idx int, status string, exitCode *int)
	// Cancelled is closed when the server asks the job to stop.
	Cancelled() <-chan struct{}
}

// Shell is where commands run.
type Shell interface {
	// Prepare creates the workspace and unpacks the source (may be nil).
	Prepare(ctx context.Context, a *protocol.Assignment, source io.Reader) error
	// Run executes a script in the workspace; returns the exit code.
	Run(ctx context.Context, a *protocol.Assignment, stepIdx int, script string, env map[string]string, out io.Writer) (int, error)
	// Cleanup removes the workspace.
	Cleanup(a *protocol.Assignment)
}

// ErrStartFailed wraps errors that happen before a process could start.
var ErrStartFailed = errors.New("could not start")

// Execute runs every step and returns the job's final result.
func Execute(ctx context.Context, a *protocol.Assignment, sh Shell, source func(context.Context) (io.ReadCloser, error), rep Reporter) protocol.CompleteRequest {
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = time.Hour
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Translate a server-side cancel into context cancellation.
	var cancelledByServer bool
	var mu sync.Mutex
	go func() {
		select {
		case <-rep.Cancelled():
			mu.Lock()
			cancelledByServer = true
			mu.Unlock()
			cancel()
		case <-ctx.Done():
		}
	}()
	wasCancelled := func() bool { mu.Lock(); defer mu.Unlock(); return cancelledByServer }

	batch := NewBatcher(rep.Log, 400*time.Millisecond, 32<<10)
	defer batch.Close()
	secretValues := make([]string, 0, len(a.Secrets))
	for _, v := range a.Secrets {
		secretValues = append(secretValues, v)
	}
	out := NewMasker(batch, secretValues)
	defer out.Flush() // runs before batch.Close
	sysf := func(format string, args ...any) {
		fmt.Fprintf(out, "\x1b[2m[remora] "+format+"\x1b[0m\n", args...)
	}

	defer sh.Cleanup(a)
	var src io.ReadCloser
	if a.HasSource && source != nil {
		var err error
		if src, err = source(ctx); err != nil {
			sysf("could not download source: %v", err)
			return protocol.CompleteRequest{Status: "failed", Error: "source download failed: " + err.Error()}
		}
		defer src.Close()
	}
	sysf("preparing workspace at %s", short(a.SHA))
	if err := sh.Prepare(ctx, a, readerOrNil(src)); err != nil {
		sysf("workspace setup failed: %v", err)
		return protocol.CompleteRequest{Status: "failed", Error: "workspace setup failed: " + err.Error()}
	}

	for i, st := range a.Steps {
		if ctx.Err() != nil {
			break
		}
		fmt.Fprintf(out, "%s%d\n", StepMarker, i)
		rep.Step(i, "running", nil)
		env := mergeEnv(mergeEnv(a.Env, st.Env), a.Secrets) // secrets win: a step can't shadow them by accident
		stepCtx := ctx
		var stepCancel context.CancelFunc = func() {}
		if st.Timeout > 0 {
			stepCtx, stepCancel = context.WithTimeout(ctx, st.Timeout)
		}
		started := time.Now()
		code, err := sh.Run(stepCtx, a, i, st.Run, env, out)
		stepTimedOut := errors.Is(stepCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		stepCancel()
		out.Flush()
		batch.Flush()

		switch {
		case wasCancelled():
			sysf("step cancelled after %s", round(time.Since(started)))
			rep.Step(i, "cancelled", nil)
			return protocol.CompleteRequest{Status: "cancelled", Error: "cancelled"}
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			sysf("job timed out after %s", timeout)
			rep.Step(i, "failed", nil)
			return protocol.CompleteRequest{Status: "failed", Error: fmt.Sprintf("job timed out after %s", timeout)}
		case stepTimedOut:
			sysf("step timed out after %s", st.Timeout)
			rep.Step(i, "failed", nil)
			return protocol.CompleteRequest{Status: "failed", Error: fmt.Sprintf("step %q timed out after %s", st.Name, st.Timeout)}
		case err != nil:
			sysf("%v", err)
			rep.Step(i, "failed", nil)
			return protocol.CompleteRequest{Status: "failed", Error: err.Error()}
		case code != 0:
			c := code
			sysf("step %q exited with code %d after %s", st.Name, code, round(time.Since(started)))
			rep.Step(i, "failed", &c)
			return protocol.CompleteRequest{Status: "failed", ExitCode: &c, Error: fmt.Sprintf("step %q exited with code %d", st.Name, code)}
		}
		zero := 0
		rep.Step(i, "success", &zero)
	}
	if wasCancelled() {
		return protocol.CompleteRequest{Status: "cancelled", Error: "cancelled"}
	}
	zero := 0
	return protocol.CompleteRequest{Status: "success", ExitCode: &zero}
}

func readerOrNil(r io.ReadCloser) io.Reader {
	if r == nil {
		return nil
	}
	return r
}

func mergeEnv(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// SortedEnv returns KEY=VALUE pairs in a stable order.
func SortedEnv(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + "=" + env[k]
	}
	return out
}

// ShellQuote quotes s for POSIX sh.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// ValidEnvName reports whether k is a safe environment variable name.
func ValidEnvName(k string) bool {
	if k == "" {
		return false
	}
	for i, c := range k {
		if !(c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (i > 0 && c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	if sha == "" {
		return "(no source)"
	}
	return sha
}

func round(d time.Duration) time.Duration {
	if d < time.Second {
		return d.Round(time.Millisecond)
	}
	return d.Round(100 * time.Millisecond)
}

// Batcher coalesces many small writes into fewer, larger sends.
type Batcher struct {
	send     func([]byte)
	maxBytes int

	mu     sync.Mutex
	buf    []byte
	stop   chan struct{}
	done   chan struct{}
	closed bool
}

func NewBatcher(send func([]byte), every time.Duration, maxBytes int) *Batcher {
	b := &Batcher{send: send, maxBytes: maxBytes, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(b.done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				b.Flush()
			case <-b.stop:
				b.Flush()
				return
			}
		}
	}()
	return b
}

func (b *Batcher) Write(p []byte) (int, error) {
	b.mu.Lock()
	b.buf = append(b.buf, p...)
	full := len(b.buf) >= b.maxBytes
	b.mu.Unlock()
	if full {
		b.Flush()
	}
	return len(p), nil
}

func (b *Batcher) Flush() {
	b.mu.Lock()
	data := b.buf
	b.buf = nil
	b.mu.Unlock()
	if len(data) > 0 {
		b.send(data)
	}
}

func (b *Batcher) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.mu.Unlock()
	close(b.stop)
	<-b.done
}

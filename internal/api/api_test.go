package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heysubinoy/remora/internal/agent"
	"github.com/heysubinoy/remora/internal/api"
	"github.com/heysubinoy/remora/internal/connector"
	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/logs"
	"github.com/heysubinoy/remora/internal/mcp"
	"github.com/heysubinoy/remora/internal/repo"
	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
)

type harness struct {
	t      *testing.T
	srv    *httptest.Server
	st     *store.Store
	admin  string
	reader string
	repo   string
	secret string // webhook secret, for signing test deliveries
}

func newHarness(t *testing.T, pipelineYML string) *harness {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	lg, _ := logs.New(filepath.Join(dir, "logs"))
	repos, _ := repo.NewManager(filepath.Join(dir, "repos"))
	box, _ := secret.LoadBox("", filepath.Join(dir, "key"))
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := engine.New(st, lg, repos, box, events.NewBus(), quiet)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go e.Run(ctx, 0)
	s := api.New(e, connector.NewSSHPool(e, quiet), api.Config{}, nil, quiet)
	s.MCP = mcp.Handler(e)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	admin, _, _ := st.CreateAPIToken(ctx, "admin", store.ScopeAdmin)
	reader, _, _ := st.CreateAPIToken(ctx, "bot", store.ScopeRead)

	// A real Git repo with the pipeline.
	r := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = r
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	git("init", "--quiet", "--initial-branch=main")
	git("config", "receive.denyCurrentBranch", "updateInstead")
	os.WriteFile(filepath.Join(r, "remora.yml"), []byte(pipelineYML), 0o644)
	os.WriteFile(filepath.Join(r, "greeting.txt"), []byte("hello from the repo\n"), 0o644)
	git("add", ".")
	git("commit", "--quiet", "-m", "init")
	return &harness{t: t, srv: srv, st: st, admin: admin, reader: reader, repo: r}
}

func (h *harness) do(method, path, token string, body any, out any) int {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, h.srv.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

const yml = `version: 1
jobs:
  read:
    steps:
      - name: Read a file from the checkout
        run: cat greeting.txt
      - run: echo "build $REMORA_BUILD_NUMBER of $REMORA_PIPELINE"
  after:
    needs: read
    steps: [echo done]
`

func TestEndToEndAgentBuild(t *testing.T) {
	h := newHarness(t, yml)

	// Create the pipeline (the server verifies it can read the repo).
	var p store.Pipeline
	if code := h.do("POST", "/api/v1/pipelines", h.admin, map[string]any{"name": "App", "repoUrl": h.repo}, &p); code != 201 {
		t.Fatalf("create pipeline: %d", code)
	}

	// Enroll a machine the way the install script does.
	var join struct {
		Token    string            `json:"token"`
		Commands map[string]string `json:"commands"`
	}
	if code := h.do("POST", "/api/v1/join-tokens", h.admin, map[string]any{"labels": []string{"e2e"}}, &join); code != 201 {
		t.Fatalf("join token: %d", code)
	}
	if !strings.Contains(join.Commands["unix"], join.Token) {
		t.Errorf("install command missing token: %s", join.Commands["unix"])
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ag, err := agent.Start(ctx, agent.Options{
		Server: h.srv.URL, JoinToken: join.Token, Name: "E2E Box",
		ConfigPath: filepath.Join(t.TempDir(), "agent.json"), WorkDir: t.TempDir(), Slots: 1,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	go ag.Run(ctx)

	var b store.Build
	if code := h.do("POST", "/api/v1/pipelines/"+p.Slug+"/builds", h.admin, nil, &b); code != 201 {
		t.Fatalf("trigger: %d", code)
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		h.do("GET", "/api/v1/builds/"+b.ID, h.reader, nil, &b)
		if store.BuildTerminal(b.Status) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if b.Status != store.BuildSuccess {
		for _, j := range b.Jobs {
			t.Logf("job %s: %s %s", j.Key, j.Status, j.Error)
		}
		t.Fatalf("build status = %s", b.Status)
	}
	read := b.Jobs[0]
	if read.MachineName != "e2e-box" {
		t.Errorf("machine name = %q, want slugified e2e-box", read.MachineName)
	}
	if len(read.StepRuns) != 2 || read.StepRuns[0].Status != "success" || read.StepRuns[1].ExitCode == nil {
		t.Errorf("step records wrong: %+v", read.StepRuns)
	}

	// The log contains the repo file (source archive worked) and env vars.
	req, _ := http.NewRequest("GET", h.srv.URL+"/api/v1/jobs/"+read.ID+"/log", nil)
	req.Header.Set("Authorization", "Bearer "+h.reader)
	resp, _ := http.DefaultClient.Do(req)
	logText, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{"hello from the repo", "build 1 of app", "\x1estep:1"} {
		if !strings.Contains(string(logText), want) {
			t.Errorf("log missing %q:\n%s", want, logText)
		}
	}

	// MCP: an agent with a read token can inspect the build...
	mcpCall := func(token, tool string, args map[string]any) string {
		body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}}
		bb, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", h.srv.URL+"/mcp", bytes.NewReader(bb))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return string(out)
	}
	if out := mcpCall(h.reader, "tail_logs", map[string]any{"job": read.ID, "contains": "hello"}); !strings.Contains(out, "hello from the repo") {
		t.Errorf("MCP tail_logs: %s", out)
	}
	// ...but cannot start one.
	if out := mcpCall(h.reader, "trigger_build", map[string]any{"pipeline": p.Slug}); !strings.Contains(out, "needs write") {
		t.Errorf("read token was allowed to trigger via MCP: %s", out)
	}
}

func TestAuthAndScopes(t *testing.T) {
	h := newHarness(t, yml)
	cases := []struct {
		method, path, token string
		want                int
	}{
		{"GET", "/api/v1/builds", "", 401},
		{"GET", "/api/v1/builds", "rmr_not-a-real-token", 401},
		{"GET", "/api/v1/builds", h.reader, 200},
		{"POST", "/api/v1/pipelines", h.reader, 403},
		{"GET", "/api/v1/tokens", h.reader, 403},
		{"GET", "/api/v1/tokens", h.admin, 200},
		{"POST", "/mcp", "", 401},
		{"GET", "/healthz", "", 200},
		{"GET", "/readyz", "", 200},
		{"GET", "/api/v1/schema/pipeline.json", "", 200},
	}
	for _, c := range cases {
		var body any
		if c.method == "POST" {
			body = map[string]any{}
		}
		if got := h.do(c.method, c.path, c.token, body, nil); got != c.want {
			t.Errorf("%s %s (token=%v): %d, want %d", c.method, c.path, c.token != "", got, c.want)
		}
	}
}

func TestCookieSessionBlocksCrossSiteWrites(t *testing.T) {
	h := newHarness(t, yml)
	login, _ := json.Marshal(map[string]string{"token": h.admin})
	resp, err := http.Post(h.srv.URL+"/api/v1/session", "application/json", bytes.NewReader(login))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("login: %v %v", err, resp.StatusCode)
	}
	cookie := resp.Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("session cookie must be HttpOnly + SameSite=Strict: %+v", cookie)
	}
	post := func(origin string) int {
		req, _ := http.NewRequest("POST", h.srv.URL+"/api/v1/join-tokens", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		r, _ := http.DefaultClient.Do(req)
		r.Body.Close()
		return r.StatusCode
	}
	if code := post("https://evil.example"); code != 403 {
		t.Errorf("cross-site write with cookie: %d, want 403", code)
	}
	if code := post(h.srv.URL); code != 201 {
		t.Errorf("same-origin write with cookie: %d, want 201", code)
	}
}

func TestValidateAndCommitRejectInvalid(t *testing.T) {
	h := newHarness(t, yml)
	var p store.Pipeline
	h.do("POST", "/api/v1/pipelines", h.admin, map[string]any{"name": "App", "repoUrl": h.repo}, &p)

	var a struct {
		Problems []struct {
			Line     int    `json:"line"`
			Message  string `json:"message"`
			Severity string `json:"severity"`
		} `json:"problems"`
	}
	h.do("POST", "/api/v1/validate", h.reader, map[string]string{"content": "version: 1\njobs:\n  a:\n    runs-on: gpu\n    steps: [x]\n"}, &a)
	if len(a.Problems) != 1 || a.Problems[0].Severity != "warning" || !strings.Contains(a.Problems[0].Message, "no machine") {
		t.Errorf("expected a fleet warning, got %+v", a.Problems)
	}

	var file struct {
		Commit struct{ SHA string } `json:"commit"`
	}
	h.do("GET", "/api/v1/pipelines/"+p.ID+"/file", h.reader, nil, &file)
	bad := map[string]any{"baseSha": file.Commit.SHA, "content": "version: 1\njobs:\n  a:\n    needs: ghost\n    steps: [x]\n", "message": "x"}
	if code := h.do("PUT", "/api/v1/pipelines/"+p.ID+"/file", h.admin, bad, nil); code != 422 {
		t.Errorf("invalid pipeline commit: %d, want 422", code)
	}
	if code := h.do("PUT", "/api/v1/pipelines/"+p.ID+"/file", h.reader, bad, nil); code != 403 {
		t.Errorf("read token commit: %d, want 403", code)
	}
	good := map[string]any{"baseSha": file.Commit.SHA, "content": yml + "  extra:\n    steps: [echo hi]\n", "message": "add extra"}
	if code := h.do("PUT", "/api/v1/pipelines/"+p.ID+"/file", h.admin, good, nil); code != 200 {
		t.Errorf("valid commit: %d", code)
	}
	if code := h.do("PUT", "/api/v1/pipelines/"+p.ID+"/file", h.admin, good, nil); code != 409 {
		t.Errorf("stale base commit: %d, want 409", code)
	}
}

func TestPipelineCreateRejectsBadInput(t *testing.T) {
	h := newHarness(t, yml)
	var resp struct {
		Fields map[string]string `json:"fields"`
	}
	code := h.do("POST", "/api/v1/pipelines", h.admin, map[string]any{"name": "", "repoUrl": "--upload-pack=evil", "branch": "../x", "path": "/etc/passwd"}, &resp)
	if code != 422 {
		t.Fatalf("code %d", code)
	}
	for _, f := range []string{"name", "repoUrl", "branch", "path"} {
		if resp.Fields[f] == "" {
			t.Errorf("expected field error for %s: %v", f, resp.Fields)
		}
	}
}

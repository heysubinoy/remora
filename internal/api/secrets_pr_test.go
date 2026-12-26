package api_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heysubinoy/remora/internal/agent"
	"github.com/heysubinoy/remora/internal/store"
)

const secretYML = `version: 1
on:
  pull_request:
jobs:
  deploy:
    secrets: [DEPLOY_TOKEN]
    steps:
      - echo "using $DEPLOY_TOKEN to deploy"
`

func (h *harness) startAgent(ctx context.Context) {
	h.t.Helper()
	var join struct{ Token string }
	if code := h.do("POST", "/api/v1/join-tokens", h.admin, map[string]any{}, &join); code != 201 {
		h.t.Fatalf("join token: %d", code)
	}
	ag, err := agent.Start(ctx, agent.Options{
		Server: h.srv.URL, JoinToken: join.Token, Name: "box",
		ConfigPath: filepath.Join(h.t.TempDir(), "agent.json"), WorkDir: h.t.TempDir(), Slots: 1,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	go ag.Run(ctx)
}

func (h *harness) waitBuild(id string) store.Build {
	h.t.Helper()
	var b store.Build
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		h.do("GET", "/api/v1/builds/"+id, h.admin, nil, &b)
		if store.BuildTerminal(b.Status) || b.Status == store.BuildBlocked {
			return b
		}
		time.Sleep(200 * time.Millisecond)
	}
	h.t.Fatalf("build %s still %s", id, b.Status)
	return b
}

func (h *harness) jobLog(jobID string) string {
	req, _ := http.NewRequest("GET", h.srv.URL+"/api/v1/jobs/"+jobID+"/log", nil)
	req.Header.Set("Authorization", "Bearer "+h.admin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestSecretsAreInjectedMaskedAndWriteOnly(t *testing.T) {
	h := newHarness(t, secretYML)
	var p store.Pipeline
	h.do("POST", "/api/v1/pipelines", h.admin, map[string]any{"name": "App", "repoUrl": h.repo}, &p)

	// Missing secret: the build fails up front with a fix-it message, and the
	// editor's analysis warns about it.
	var b store.Build
	h.do("POST", "/api/v1/pipelines/"+p.ID+"/builds", h.admin, nil, &b)
	if b.Status != store.BuildFailed || !strings.Contains(b.Error, "DEPLOY_TOKEN (job deploy)") {
		t.Fatalf("missing secret: %s %q", b.Status, b.Error)
	}
	var an struct{ Problems []struct{ Message string } }
	h.do("POST", "/api/v1/validate", h.reader, map[string]any{"content": secretYML, "pipeline": p.ID}, &an)
	if len(an.Problems) != 1 || !strings.Contains(an.Problems[0].Message, "DEPLOY_TOKEN") {
		t.Fatalf("analysis: %+v", an)
	}

	// Only admins set secrets; names are validated; values are write-only.
	if code := h.do("PUT", "/api/v1/pipelines/"+p.ID+"/secrets/DEPLOY_TOKEN", h.reader, map[string]any{"value": "x"}, nil); code != 403 {
		t.Fatalf("reader set a secret: %d", code)
	}
	if code := h.do("PUT", "/api/v1/pipelines/"+p.ID+"/secrets/bad-name", h.admin, map[string]any{"value": "x"}, nil); code != 422 {
		t.Fatalf("bad name: %d", code)
	}
	if code := h.do("PUT", "/api/v1/pipelines/"+p.ID+"/secrets/DEPLOY_TOKEN", h.admin, map[string]any{"value": "tok-9f8e7d6c"}, nil); code != 204 {
		t.Fatalf("set: %d", code)
	}
	req, _ := http.NewRequest("GET", h.srv.URL+"/api/v1/pipelines/"+p.ID+"/secrets", nil)
	req.Header.Set("Authorization", "Bearer "+h.reader)
	resp, _ := http.DefaultClient.Do(req)
	listing, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(listing), `"DEPLOY_TOKEN"`) || strings.Contains(string(listing), "tok-9f8e7d6c") {
		t.Fatalf("listing: %s", listing)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.startAgent(ctx)
	h.do("POST", "/api/v1/pipelines/"+p.ID+"/builds", h.admin, nil, &b)
	b = h.waitBuild(b.ID)
	if b.Status != store.BuildSuccess {
		t.Fatalf("build: %s %s", b.Status, b.Error)
	}
	log := h.jobLog(b.Jobs[0].ID)
	if strings.Contains(log, "tok-9f8e7d6c") || !strings.Contains(log, "using *** to deploy") {
		t.Fatalf("secret not injected+masked:\n%s", log)
	}
	if code := h.do("DELETE", "/api/v1/pipelines/"+p.ID+"/secrets/DEPLOY_TOKEN", h.admin, nil, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
}

func TestPullRequestBuilds(t *testing.T) {
	h := newHarness(t, secretYML)
	var p store.Pipeline
	h.do("POST", "/api/v1/pipelines", h.admin, map[string]any{"name": "App", "repoUrl": h.repo}, &p)
	h.do("PUT", "/api/v1/pipelines/"+p.ID+"/secrets/DEPLOY_TOKEN", h.admin, map[string]any{"value": "tok-9f8e7d6c"}, nil)
	var info struct{ Secret string }
	h.do("GET", "/api/v1/pipelines/"+p.ID+"/webhook", h.admin, nil, &info)
	h.secret = info.Secret

	// A feature branch, published the way GitHub does: refs/pull/7/head.
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = h.repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("checkout", "--quiet", "-b", "feature")
	sha := h.commit("feature.txt", "new\n", "Add feature")
	git("update-ref", "refs/pull/7/head", sha)
	git("checkout", "--quiet", "main")

	pr := func(action, headRepo string) map[string]any {
		return map[string]any{"action": action, "number": 7, "pull_request": map[string]any{
			"title": "Add feature", "user": map[string]any{"login": "ada"},
			"head": map[string]any{"sha": sha, "ref": "feature", "repo": map[string]any{"full_name": headRepo}},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/app"}},
		}}
	}
	hdr := map[string]string{"X-GitHub-Event": "pull_request", "X-Hub-Signature-256": "SIGN"}

	if code, out := h.hook(p.ID, hdr, pr("labeled", "acme/app")); code != 202 {
		t.Fatalf("labeled: %d %v", code, out)
	}
	code, out := h.hook(p.ID, hdr, pr("opened", "acme/app"))
	if code != 201 {
		t.Fatalf("opened: %d %v", code, out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.startAgent(ctx)
	b := h.waitBuild(out["build"].(string))
	if b.Status != store.BuildSuccess || b.PR != 7 || b.Branch != "feature" || b.BaseBranch != "main" || b.Trigger != "pull_request" || b.SHA != sha {
		t.Fatalf("same-repo PR build: %+v", b)
	}
	if log := h.jobLog(b.Jobs[0].ID); !strings.Contains(log, "using *** to deploy") {
		t.Fatalf("same-repo PR should get secrets:\n%s", log)
	}
	// The same head commit again (e.g. "reopened") doesn't build twice.
	if code, out := h.hook(p.ID, hdr, pr("reopened", "acme/app")); code != 200 || !strings.Contains(out["message"].(string), "already built") {
		t.Fatalf("repeat: %d %v", code, out)
	}

	// A fork: the build waits for approval and its jobs get no secrets.
	git("checkout", "--quiet", "feature")
	forkSHA := h.commit("fork.txt", "from a fork\n", "Fork change")
	git("update-ref", "refs/pull/7/head", forkSHA)
	git("checkout", "--quiet", "main")
	sha = forkSHA
	code, out = h.hook(p.ID, hdr, pr("synchronize", "mallory/app"))
	if code != 201 || !strings.Contains(out["message"].(string), "fork") {
		t.Fatalf("fork: %d %v", code, out)
	}
	b = h.waitBuild(out["build"].(string))
	if b.Status != store.BuildBlocked || !b.Untrusted {
		t.Fatalf("fork build should wait for approval: %+v", b)
	}
	if code := h.do("POST", "/api/v1/jobs/"+b.Jobs[0].ID+"/approve", h.admin, nil, nil); code/100 != 2 {
		t.Fatalf("approve: %d", code)
	}
	b = h.waitBuild(b.ID)
	log := h.jobLog(b.Jobs[0].ID)
	if b.Status != store.BuildSuccess || !strings.Contains(log, "secrets withheld") || !strings.Contains(log, "using  to deploy") {
		t.Fatalf("fork build: %s\n%s", b.Status, log)
	}
}

func TestNewPullRequestCommitCancelsOlderBuilds(t *testing.T) {
	h := newHarness(t, "version: 1\non:\n  pull_request:\njobs:\n  a:\n    steps: [echo hi]\n")
	var p store.Pipeline
	h.do("POST", "/api/v1/pipelines", h.admin, map[string]any{"name": "App", "repoUrl": h.repo}, &p)
	var info struct{ Secret string }
	h.do("GET", "/api/v1/pipelines/"+p.ID+"/webhook", h.admin, nil, &info)
	h.secret = info.Secret
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = h.repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	event := func(sha string) (int, map[string]any) {
		git("update-ref", "refs/pull/3/head", sha)
		return h.hook(p.ID, map[string]string{"X-GitHub-Event": "pull_request", "X-Hub-Signature-256": "SIGN"}, map[string]any{
			"action": "synchronize", "number": 3, "pull_request": map[string]any{
				"title": "WIP", "user": map[string]any{"login": "ada"},
				"head": map[string]any{"sha": sha, "ref": "wip", "repo": map[string]any{"full_name": "acme/app"}},
				"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/app"}},
			}})
	}
	git("checkout", "--quiet", "-b", "wip")
	first := h.commit("a.txt", "1\n", "first")
	_, out := event(first) // no machines: stays queued
	oldID := out["build"].(string)
	second := h.commit("a.txt", "2\n", "second")
	code, out := event(second)
	if code != 201 || !strings.Contains(out["message"].(string), "cancelled 1 older") {
		t.Fatalf("second event: %d %v", code, out)
	}
	var old store.Build
	h.do("GET", "/api/v1/builds/"+oldID, h.admin, nil, &old)
	if old.Status != store.BuildCancelled || !strings.Contains(old.Jobs[0].Error, "superseded by #2") {
		t.Fatalf("old build: %s %q", old.Status, old.Jobs[0].Error)
	}
}

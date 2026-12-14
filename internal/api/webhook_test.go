package api_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const pushYML = `version: 1
on:
  push:
    branches: [main]
jobs:
  hello:
    steps: [echo hi]
`

func (h *harness) hook(id string, headers map[string]string, payload any) (int, map[string]any) {
	h.t.Helper()
	body, _ := json.Marshal(payload)
	req, _ := http.NewRequest("POST", h.srv.URL+"/hooks/"+id, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		if v == "SIGN" {
			v = sign(h.secret, body)
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func (h *harness) commit(file, content, msg string) string {
	h.t.Helper()
	os.WriteFile(filepath.Join(h.repo, file), []byte(content), 0o644)
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = h.repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=a@a", "GIT_COMMITTER_NAME=Ada", "GIT_COMMITTER_EMAIL=a@a")
		out, err := cmd.CombinedOutput()
		if err != nil {
			h.t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("add", ".")
	run("commit", "--quiet", "-m", msg)
	return run("rev-parse", "HEAD")
}

func TestWebhookPushStartsOneBuild(t *testing.T) {
	h := newHarness(t, pushYML)
	var p struct {
		ID         string `json:"id"`
		HasWebhook bool   `json:"hasWebhook"`
	}
	if code := h.do("POST", "/api/v1/pipelines", h.admin, map[string]any{"name": "App", "repoUrl": h.repo}, &p); code != 201 || !p.HasWebhook {
		t.Fatalf("create: %d %+v", code, p)
	}

	// Only admins see the secret.
	if code := h.do("GET", "/api/v1/pipelines/"+p.ID+"/webhook", h.reader, nil, nil); code != 403 {
		t.Fatalf("reader got webhook info: %d", code)
	}
	var info struct {
		Enabled bool   `json:"enabled"`
		Secret  string `json:"secret"`
		URL     string `json:"url"`
	}
	h.do("GET", "/api/v1/pipelines/"+p.ID+"/webhook", h.admin, nil, &info)
	if !info.Enabled || !strings.HasPrefix(info.Secret, "rmw_") || !strings.HasSuffix(info.URL, "/hooks/"+p.ID) {
		t.Fatalf("webhook info: %+v", info)
	}
	h.secret = info.Secret

	gh := func(event string) map[string]string {
		return map[string]string{"X-GitHub-Event": event, "X-Hub-Signature-256": "SIGN"}
	}
	if code, _ := h.hook(p.ID, map[string]string{"X-GitHub-Event": "push", "X-Hub-Signature-256": "sha256=00"}, map[string]any{"ref": "refs/heads/main"}); code != 401 {
		t.Fatalf("bad signature: %d", code)
	}
	if code, _ := h.hook(p.ID, map[string]string{"X-GitHub-Event": "push"}, map[string]any{"ref": "refs/heads/main"}); code != 401 {
		t.Fatalf("unsigned: %d", code)
	}
	if code, _ := h.hook(p.ID, gh("ping"), map[string]any{"zen": "hi"}); code != 200 {
		t.Fatalf("ping: %d", code)
	}
	if code, out := h.hook(p.ID, gh("push"), map[string]any{"ref": "refs/heads/feature", "after": "abc"}); code != 202 || !strings.Contains(out["message"].(string), "feature") {
		t.Fatalf("other branch: %d %v", code, out)
	}
	if code, _ := h.hook(p.ID, gh("issues"), map[string]any{}); code != 202 {
		t.Fatalf("other event: %d", code)
	}

	sha := h.commit("greeting.txt", "changed\n", "Change the greeting")
	push := map[string]any{"ref": "refs/heads/main", "after": sha, "head_commit": map[string]any{"id": sha, "message": "Change the greeting", "author": map[string]any{"name": "Ada"}}}
	code, out := h.hook(p.ID, gh("push"), push)
	if code != 201 || out["number"] != float64(1) {
		t.Fatalf("push: %d %v", code, out)
	}
	var b struct {
		SHA, Trigger, Author string
	}
	h.do("GET", "/api/v1/builds/"+out["build"].(string), h.admin, nil, &b)
	if b.SHA != sha || b.Trigger != "push" || b.Author != "Ada" {
		t.Fatalf("build: %+v", b)
	}

	// Redelivery (GitHub "Redeliver", or the poller seeing the same commit)
	// must not start a second build. GitLab's token header works too.
	if code, out := h.hook(p.ID, map[string]string{"X-Gitlab-Event": "Push Hook", "X-Gitlab-Token": h.secret}, map[string]any{"ref": "refs/heads/main", "checkout_sha": sha}); code != 200 || !strings.Contains(out["message"].(string), "already") {
		t.Fatalf("redelivery: %d %v", code, out)
	}
	var list struct{ Builds []any }
	h.do("GET", "/api/v1/builds?pipeline="+p.ID, h.admin, nil, &list)
	if len(list.Builds) != 1 {
		t.Fatalf("want 1 build, got %d", len(list.Builds))
	}

	// The settings page sees the last delivery.
	var after struct {
		LastReceived struct{ Status int } `json:"lastReceived"`
	}
	h.do("GET", "/api/v1/pipelines/"+p.ID+"/webhook", h.admin, nil, &after)
	if after.LastReceived.Status != 200 {
		t.Fatalf("last delivery: %+v", after)
	}

	// Rotating invalidates the old secret; turning off removes the endpoint.
	h.do("POST", "/api/v1/pipelines/"+p.ID+"/webhook", h.admin, nil, nil)
	if code, _ := h.hook(p.ID, gh("ping"), map[string]any{}); code != 401 {
		t.Fatalf("old secret after rotate: %d", code)
	}
	h.do("DELETE", "/api/v1/pipelines/"+p.ID+"/webhook", h.admin, nil, nil)
	if code, _ := h.hook(p.ID, gh("ping"), map[string]any{}); code != 404 {
		t.Fatalf("after disable: %d", code)
	}
}

package forge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/heysubinoy/remora/internal/store"
)

func TestDetect(t *testing.T) {
	cases := []struct {
		url, kind, repo, api string
	}{
		{"https://github.com/acme/shop.git", GitHub, "acme/shop", "https://api.github.com"},
		{"git@github.com:acme/shop.git", GitHub, "acme/shop", "https://api.github.com"},
		{"ssh://git@github.com/acme/shop", GitHub, "acme/shop", "https://api.github.com"},
		{"https://gitlab.com/group/sub/proj.git", GitLab, "group/sub/proj", "https://gitlab.com/api/v4"},
		{"https://github.acme.internal/team/app", GitHub, "team/app", "https://github.acme.internal/api/v3"},
		{"https://gitlab.acme.dev/team/app", GitLab, "team/app", "https://gitlab.acme.dev/api/v4"},
	}
	for _, c := range cases {
		f, ok := Detect(c.url)
		if !ok || f.Kind != c.kind || f.Repo != c.repo || f.API != c.api {
			t.Errorf("Detect(%q) = %+v %v", c.url, f, ok)
		}
	}
	for _, u := range []string{"/srv/git/app", "https://bitbucket.org/a/b", "https://github.com/onlyowner", "file:///tmp/x"} {
		if f, ok := Detect(u); ok {
			t.Errorf("Detect(%q) = %+v, want no forge", u, f)
		}
	}
}

func TestVerify(t *testing.T) {
	body := []byte(`{"ref":"refs/heads/main"}`)
	m := hmac.New(sha256.New, []byte("s3cret"))
	m.Write(body)
	sig := hex.EncodeToString(m.Sum(nil))
	ok := []http.Header{
		{"X-Hub-Signature-256": {"sha256=" + sig}},
		{"X-Gitea-Signature": {sig}},
		{"X-Gitlab-Token": {"s3cret"}},
		{"X-Remora-Token": {"s3cret"}},
	}
	for _, h := range ok {
		if err := Verify(h, body, "s3cret"); err != nil {
			t.Errorf("Verify(%v) = %v", h, err)
		}
	}
	bad := []http.Header{
		{},
		{"X-Hub-Signature-256": {sig}}, // missing sha256= prefix
		{"X-Hub-Signature-256": {"sha256=" + sig[:10]}},
		{"X-Gitlab-Token": {"nope"}},
		// A valid token header must not rescue a bad signature.
		{"X-Hub-Signature-256": {"sha256=00"}, "X-Gitlab-Token": {"s3cret"}},
	}
	for _, h := range bad {
		if err := Verify(h, body, "s3cret"); err == nil {
			t.Errorf("Verify(%v) accepted", h)
		}
	}
	if Verify(http.Header{"X-Gitlab-Token": {""}}, body, "") == nil {
		t.Error("empty secret accepted")
	}
	// Signature over a different body fails.
	if Verify(http.Header{"X-Hub-Signature-256": {"sha256=" + sig}}, []byte(`{}`), "s3cret") == nil {
		t.Error("tampered body accepted")
	}
}

func TestParsePush(t *testing.T) {
	gh := `{"ref":"refs/heads/main","after":"aaa","head_commit":{"id":"aaa","message":"Fix\n\nbody","author":{"name":"Ada"}},"pusher":{"name":"ada"}}`
	p, err := ParsePush([]byte(gh))
	if err != nil || p.Branch != "main" || p.SHA != "aaa" || p.Author != "Ada" || p.Deleted {
		t.Fatalf("github: %+v %v", p, err)
	}
	gl := `{"ref":"refs/heads/dev","before":"x","after":"bbb","checkout_sha":"bbb","user_name":"Grace","commits":[{"id":"zzz","message":"old"},{"id":"bbb","message":"new","author":{"name":"G. Hopper"}}]}`
	p, err = ParsePush([]byte(gl))
	if err != nil || p.Branch != "dev" || p.SHA != "bbb" || p.Message != "new" || p.Author != "G. Hopper" {
		t.Fatalf("gitlab: %+v %v", p, err)
	}
	p, _ = ParsePush([]byte(`{"ref":"refs/heads/old","after":"0000000000000000000000000000000000000000","deleted":true}`))
	if !p.Deleted {
		t.Fatal("deletion not detected")
	}
	if _, err := ParsePush([]byte(`{"ref":"refs/tags/v1","after":"ccc"}`)); err == nil {
		t.Fatal("tag push accepted as branch")
	}
	if _, err := ParsePush([]byte(`not json`)); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestEventType(t *testing.T) {
	for h, want := range map[string]string{"push": "push", "Push Hook": "push", "ping": "ping", "pull_request": "pull_request"} {
		hdr := http.Header{"X-Github-Event": {h}}
		if h == "Push Hook" {
			hdr = http.Header{"X-Gitlab-Event": {h}}
		}
		if got := EventType(hdr); got != want {
			t.Errorf("EventType(%q) = %q, want %q", h, got, want)
		}
	}
}

func TestSetStatus(t *testing.T) {
	type call struct {
		path, auth string
		body       map[string]string
	}
	var got []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		json.NewDecoder(r.Body).Decode(&b)
		got = append(got, call{r.URL.EscapedPath(), r.Header.Get("Authorization") + r.Header.Get("PRIVATE-TOKEN"), b})
		if b["state"] == "running" && r.Header.Get("PRIVATE-TOKEN") != "" && len(got) > 2 {
			w.WriteHeader(400)
			w.Write([]byte(`{"message":"Cannot transition status via :run from :running"}`))
			return
		}
		if r.Header.Get("Authorization") == "Bearer revoked" {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(201)
	}))
	defer srv.Close()
	ctx := context.Background()

	gh := Forge{Kind: GitHub, Repo: "acme/shop", API: srv.URL}
	if err := gh.SetStatus(ctx, srv.Client(), "tok", "abc", Status{State: StateRunning, Context: "remora/shop", Description: "Build #1 is running", TargetURL: "https://ci/builds/1"}); err != nil {
		t.Fatal(err)
	}
	c := got[0]
	if c.path != "/repos/acme/shop/statuses/abc" || c.auth != "Bearer tok" || c.body["state"] != "pending" || c.body["context"] != "remora/shop" || c.body["target_url"] != "https://ci/builds/1" {
		t.Fatalf("github call: %+v", c)
	}

	gl := Forge{Kind: GitLab, Repo: "group/sub/proj", API: srv.URL}
	if err := gl.SetStatus(ctx, srv.Client(), "gltok", "def", Status{State: StateFailure, Context: "remora/proj"}); err != nil {
		t.Fatal(err)
	}
	c = got[1]
	if c.path != "/projects/group%2Fsub%2Fproj/statuses/def" || c.auth != "gltok" || c.body["state"] != "failed" || c.body["name"] != "remora/proj" {
		t.Fatalf("gitlab call: %+v", c)
	}
	// GitLab refusing a repeated state is not an error.
	if err := gl.SetStatus(ctx, srv.Client(), "gltok", "def", Status{State: StateRunning}); err != nil {
		t.Fatalf("repeat state: %v", err)
	}
	// A revoked token surfaces a helpful error.
	err := gh.SetStatus(ctx, srv.Client(), "revoked", "abc", Status{State: StateSuccess})
	if se, ok := err.(*StatusError); !ok || se.Code != 401 {
		t.Fatalf("revoked: %v", err)
	}
}

func TestDescribe(t *testing.T) {
	start := time.Unix(0, 0)
	end := start.Add(125 * time.Second)
	cases := map[string]*store.Build{
		"Build #3 passed in 2m5s":          {Number: 3, Status: store.BuildSuccess, StartedAt: &start, FinishedAt: &end},
		"Build #4 failed: remora.yml: bad": {Number: 4, Status: store.BuildFailed, Error: "remora.yml: bad\nmore"},
		"Build #5 is waiting for approval": {Number: 5, Status: store.BuildBlocked},
	}
	for want, b := range cases {
		if got := Describe(b); got != want {
			t.Errorf("Describe = %q, want %q", got, want)
		}
	}
	if StateFor(store.BuildBlocked) != StatePending || StateFor(store.BuildCancelled) != StateError {
		t.Error("StateFor mapping")
	}
}

func TestParsePullRequest(t *testing.T) {
	gh := `{"action":"synchronize","number":12,"pull_request":{"title":"Faster","user":{"login":"ada"},
	  "head":{"sha":"aaa","ref":"fast","repo":{"full_name":"ada/shop"}},"base":{"ref":"main","repo":{"full_name":"acme/shop"}}}}`
	pr, err := ParsePullRequest([]byte(gh))
	if err != nil || pr.Number != 12 || pr.Action != "updated" || !pr.Fork || pr.Ref != "refs/pull/12/head" || pr.HeadBranch != "fast" || !pr.Buildable() {
		t.Fatalf("github: %+v %v", pr, err)
	}
	gl := `{"object_kind":"merge_request","user":{"name":"Grace","username":"grace"},"object_attributes":{"iid":4,"title":"Fix","action":"update",
	  "source_branch":"fix","target_branch":"main","source_project_id":9,"target_project_id":9,"last_commit":{"id":"bbb"}}}`
	pr, err = ParsePullRequest([]byte(gl))
	if err != nil || pr.Number != 4 || pr.Fork || pr.Ref != "refs/merge-requests/4/head" || pr.Buildable() {
		t.Fatalf("gitlab title edit should not build: %+v %v", pr, err)
	}
	pr, _ = ParsePullRequest([]byte(strings.Replace(gl, `"action":"update"`, `"action":"update","oldrev":"zzz"`, 1)))
	if !pr.Buildable() {
		t.Fatal("gitlab push to MR should build")
	}
	if _, err := ParsePullRequest([]byte(`{"action":"opened","number":1,"pull_request":{"head":{},"base":{}}}`)); err == nil {
		t.Fatal("incomplete payload accepted")
	}
	if EventType(http.Header{"X-Gitlab-Event": {"Merge Request Hook"}}) != "pull_request" {
		t.Fatal("gitlab MR event type")
	}
}

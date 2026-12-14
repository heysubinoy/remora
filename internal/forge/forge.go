// Package forge connects Remora to Git hosting platforms: it recognizes
// GitHub and GitLab repositories, verifies and parses their push webhooks
// (plus Gitea/Forgejo and a generic token form), and reports build results
// back as commit statuses so they show up on commits and pull requests.
package forge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Kinds of forge Remora can report statuses to.
const (
	GitHub = "github"
	GitLab = "gitlab"
)

// Forge identifies a repository on a hosting platform.
type Forge struct {
	Kind string `json:"kind"` // github | gitlab
	Host string `json:"host"`
	Repo string `json:"repo"` // owner/name (GitLab: full group/subgroup/name path)
	API  string `json:"-"`    // API base URL
}

// Detect recognizes a repository URL. github.com and gitlab.com are exact;
// self-hosted instances are recognized when the host name contains "github"
// (GitHub Enterprise, API at /api/v3) or "gitlab" (API at /api/v4).
func Detect(repoURL string) (Forge, bool) {
	host, path, ok := splitRepoURL(repoURL)
	if !ok {
		return Forge{}, false
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if strings.Count(path, "/") < 1 {
		return Forge{}, false
	}
	h := strings.ToLower(host)
	switch {
	case h == "github.com":
		return Forge{Kind: GitHub, Host: host, Repo: path, API: "https://api.github.com"}, true
	case h == "gitlab.com":
		return Forge{Kind: GitLab, Host: host, Repo: path, API: "https://gitlab.com/api/v4"}, true
	case strings.Contains(h, "github"):
		return Forge{Kind: GitHub, Host: host, Repo: path, API: "https://" + host + "/api/v3"}, true
	case strings.Contains(h, "gitlab"):
		return Forge{Kind: GitLab, Host: host, Repo: path, API: "https://" + host + "/api/v4"}, true
	}
	return Forge{}, false
}

// splitRepoURL handles https://host/path, ssh://git@host/path and git@host:path.
func splitRepoURL(s string) (host, path string, ok bool) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return "", "", false
		}
		return u.Hostname(), u.Path, true
	}
	if at := strings.Index(s, "@"); at >= 0 {
		rest := s[at+1:]
		if c := strings.Index(rest, ":"); c > 0 {
			return rest[:c], rest[c+1:], true
		}
	}
	return "", "", false
}

// ---------- webhooks ----------

// ErrSignature means the request was not signed with the pipeline's secret.
var ErrSignature = errors.New("webhook signature does not match")

// Push is the part of a push event Remora acts on.
type Push struct {
	Branch  string
	SHA     string
	Message string
	Author  string
	Deleted bool // branch deletion: nothing to build
}

// Verify checks that a webhook request carries the shared secret, in
// whichever form the sender uses:
//
//	GitHub, Gitea, Forgejo  X-Hub-Signature-256: sha256=HMAC(body)
//	Gitea, Gogs             X-Gitea-Signature / X-Gogs-Signature: HMAC(body)
//	GitLab                  X-Gitlab-Token: secret
//	anything else           X-Remora-Token: secret
func Verify(h http.Header, body []byte, secret string) error {
	if secret == "" {
		return ErrSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	if sig := h.Get("X-Hub-Signature-256"); sig != "" {
		if hmac.Equal([]byte(strings.TrimPrefix(sig, "sha256=")), []byte(want)) && strings.HasPrefix(sig, "sha256=") {
			return nil
		}
		return ErrSignature
	}
	for _, name := range []string{"X-Gitea-Signature", "X-Gogs-Signature"} {
		if sig := h.Get(name); sig != "" {
			if hmac.Equal([]byte(strings.ToLower(sig)), []byte(want)) {
				return nil
			}
			return ErrSignature
		}
	}
	for _, name := range []string{"X-Gitlab-Token", "X-Remora-Token"} {
		if tok := h.Get(name); tok != "" {
			if subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) == 1 {
				return nil
			}
			return ErrSignature
		}
	}
	return ErrSignature
}

// EventType normalizes the sender's event header: "push", "ping", or the raw
// name for events Remora ignores.
func EventType(h http.Header) string {
	for _, name := range []string{"X-GitHub-Event", "X-Gitea-Event", "X-Gogs-Event", "X-Gitlab-Event", "X-Remora-Event"} {
		if v := h.Get(name); v != "" {
			switch strings.ToLower(v) {
			case "push", "push hook":
				return "push"
			case "pull_request", "merge request hook":
				return "pull_request"
			case "ping", "system hook":
				return "ping"
			}
			return strings.ToLower(v)
		}
	}
	return "push" // generic senders: treat as push and let the payload decide
}

type commitJSON struct {
	ID      string `json:"id"`
	Message string `json:"message"`
	Author  struct {
		Name string `json:"name"`
	} `json:"author"`
}

// ParsePush reads a push payload from GitHub, GitLab, Gitea/Forgejo, or a
// generic sender ({"ref": "refs/heads/main", "after": "<sha>"}).
func ParsePush(body []byte) (*Push, error) {
	var p struct {
		Ref         string       `json:"ref"`
		After       string       `json:"after"`
		CheckoutSHA string       `json:"checkout_sha"` // GitLab
		Deleted     bool         `json:"deleted"`
		HeadCommit  *commitJSON  `json:"head_commit"`
		Commits     []commitJSON `json:"commits"`
		UserName    string       `json:"user_name"` // GitLab
		Pusher      struct {
			Name     string `json:"name"`
			Username string `json:"username"`
		} `json:"pusher"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("payload is not JSON: %w", err)
	}
	branch, ok := strings.CutPrefix(p.Ref, "refs/heads/")
	if !ok {
		return nil, fmt.Errorf("ref %q is not a branch", p.Ref)
	}
	out := &Push{Branch: branch, SHA: p.After}
	if p.CheckoutSHA != "" {
		out.SHA = p.CheckoutSHA
	}
	if out.SHA == "" || strings.Trim(out.SHA, "0") == "" || p.Deleted {
		out.Deleted = true
		return out, nil
	}
	head := p.HeadCommit
	if head == nil {
		for i := range p.Commits {
			if p.Commits[i].ID == out.SHA {
				head = &p.Commits[i]
			}
		}
	}
	if head != nil {
		out.Message, out.Author = head.Message, head.Author.Name
	}
	if out.Author == "" {
		out.Author = firstNonEmpty(p.UserName, p.Pusher.Name, p.Pusher.Username)
	}
	return out, nil
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// ---------- commit statuses ----------

// Generic states, mapped per forge in SetStatus.
const (
	StatePending = "pending"
	StateRunning = "running"
	StateSuccess = "success"
	StateFailure = "failure"
	StateError   = "error" // cancelled
)

// Status is one commit status report.
type Status struct {
	State       string
	Context     string // e.g. remora/storefront
	Description string
	TargetURL   string
}

// SetStatus posts a commit status. Tokens need `repo:status` (GitHub classic),
// "Commit statuses: write" (fine-grained), or `api` scope (GitLab).
func (f Forge) SetStatus(ctx context.Context, c *http.Client, token, sha string, s Status) error {
	if len(s.Description) > 140 {
		s.Description = s.Description[:139] + "…"
	}
	var (
		endpoint string
		body     map[string]string
		hdr      = http.Header{"Content-Type": {"application/json"}}
	)
	switch f.Kind {
	case GitHub:
		state := s.State
		if state == StateRunning {
			state = StatePending // GitHub has no running state
		}
		endpoint = fmt.Sprintf("%s/repos/%s/statuses/%s", f.API, f.Repo, url.PathEscape(sha))
		body = map[string]string{"state": state, "context": s.Context, "description": s.Description}
		hdr.Set("Authorization", "Bearer "+token)
		hdr.Set("Accept", "application/vnd.github+json")
		hdr.Set("X-GitHub-Api-Version", "2022-11-28")
	case GitLab:
		state := map[string]string{StateFailure: "failed", StateError: "canceled"}[s.State]
		if state == "" {
			state = s.State
		}
		endpoint = fmt.Sprintf("%s/projects/%s/statuses/%s", f.API, url.PathEscape(f.Repo), url.PathEscape(sha))
		body = map[string]string{"state": state, "name": s.Context, "description": s.Description}
		hdr.Set("PRIVATE-TOKEN", token)
	default:
		return fmt.Errorf("unsupported forge %q", f.Kind)
	}
	if s.TargetURL != "" {
		body["target_url"] = s.TargetURL
	}
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header = hdr
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if resp.StatusCode/100 == 2 {
		return nil
	}
	// GitLab refuses repeating the current state ("Cannot transition status
	// via :run from :running"); that is not a failure.
	if f.Kind == GitLab && resp.StatusCode == http.StatusBadRequest && bytes.Contains(msg, []byte("Cannot transition status")) {
		return nil
	}
	return &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
}

// StatusError is a non-2xx answer from the forge API.
type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string {
	hint := ""
	switch e.Code {
	case 401:
		hint = " (the repository token is invalid or expired)"
	case 403, 404:
		hint = " (the repository token can't write commit statuses)"
	}
	return fmt.Sprintf("forge answered %d%s: %s", e.Code, hint, e.Body)
}

// PullRequest is the part of a pull/merge request event Remora acts on.
type PullRequest struct {
	Number     int
	Title      string
	Author     string
	Action     string // normalized: opened, updated, reopened; anything else is ignored
	HeadSHA    string
	HeadBranch string
	BaseBranch string
	Fork       bool   // head lives in another repository: untrusted code
	Ref        string // ref to fetch the head commit from the base repository
}

// Buildable reports whether the event means "there is new code to build".
func (p *PullRequest) Buildable() bool {
	switch p.Action {
	case "opened", "updated", "reopened":
		return true
	}
	return false
}

// ParsePullRequest reads a pull request event from GitHub or Gitea/Forgejo,
// or a merge request event from GitLab.
func ParsePullRequest(body []byte) (*PullRequest, error) {
	var raw struct {
		// GitHub, Gitea
		Action      string `json:"action"`
		Number      int    `json:"number"`
		PullRequest *struct {
			Title string `json:"title"`
			User  struct {
				Login string `json:"login"`
			} `json:"user"`
			Head struct {
				SHA  string `json:"sha"`
				Ref  string `json:"ref"`
				Repo *struct {
					FullName string `json:"full_name"`
				} `json:"repo"`
			} `json:"head"`
			Base struct {
				Ref  string `json:"ref"`
				Repo *struct {
					FullName string `json:"full_name"`
				} `json:"repo"`
			} `json:"base"`
		} `json:"pull_request"`
		// GitLab
		ObjectKind string `json:"object_kind"`
		User       struct {
			Username string `json:"username"`
			Name     string `json:"name"`
		} `json:"user"`
		Attrs *struct {
			IID          int    `json:"iid"`
			Title        string `json:"title"`
			Action       string `json:"action"`
			SourceBranch string `json:"source_branch"`
			TargetBranch string `json:"target_branch"`
			SourceProj   int    `json:"source_project_id"`
			TargetProj   int    `json:"target_project_id"`
			OldRev       string `json:"oldrev"`
			LastCommit   struct {
				ID string `json:"id"`
			} `json:"last_commit"`
		} `json:"object_attributes"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("payload is not JSON: %w", err)
	}
	switch {
	case raw.ObjectKind == "merge_request" && raw.Attrs != nil:
		a := raw.Attrs
		pr := &PullRequest{
			Number: a.IID, Title: a.Title, Author: firstNonEmpty(raw.User.Name, raw.User.Username),
			HeadSHA: a.LastCommit.ID, HeadBranch: a.SourceBranch, BaseBranch: a.TargetBranch,
			Fork: a.SourceProj != a.TargetProj,
			Ref:  fmt.Sprintf("refs/merge-requests/%d/head", a.IID),
		}
		switch a.Action {
		case "open":
			pr.Action = "opened"
		case "reopen":
			pr.Action = "reopened"
		case "update":
			if a.OldRev != "" { // otherwise only the title or labels changed
				pr.Action = "updated"
			} else {
				pr.Action = "edited"
			}
		default:
			pr.Action = a.Action
		}
		return pr, pr.check()
	case raw.PullRequest != nil:
		p := raw.PullRequest
		pr := &PullRequest{
			Number: raw.Number, Title: p.Title, Author: p.User.Login,
			HeadSHA: p.Head.SHA, HeadBranch: p.Head.Ref, BaseBranch: p.Base.Ref,
			// A deleted fork has no head repo; treat it as untrusted too.
			Fork: p.Head.Repo == nil || p.Base.Repo == nil || p.Head.Repo.FullName != p.Base.Repo.FullName,
			Ref:  fmt.Sprintf("refs/pull/%d/head", raw.Number),
		}
		switch raw.Action {
		case "synchronize", "synchronized": // GitHub, Gitea
			pr.Action = "updated"
		default:
			pr.Action = raw.Action
		}
		return pr, pr.check()
	}
	return nil, errors.New("not a pull request event")
}

func (p *PullRequest) check() error {
	if p.Number <= 0 || p.HeadSHA == "" || p.BaseBranch == "" {
		return errors.New("pull request event is missing its number, head commit or target branch")
	}
	return nil
}

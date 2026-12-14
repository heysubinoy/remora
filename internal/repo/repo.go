// Package repo talks to the Git repositories pipelines live in. Remora keeps
// a bare mirror per pipeline and drives the git CLI: reading remora.yml at a
// commit, committing edits made in the UI, and serving source archives to
// machines (so agents never need repository credentials).
package repo

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ErrConflict means the branch moved since the edit started.
var ErrConflict = errors.New("branch has moved since you loaded the pipeline")

// ErrFileNotFound means the pipeline file does not exist at that commit.
var ErrFileNotFound = errors.New("pipeline file not found in repository")

// Source identifies a repository and branch.
type Source struct {
	ID     string // pipeline id, names the mirror directory
	URL    string
	Token  string // optional HTTPS token (decrypted); never written to disk
	Branch string
}

// Commit describes a commit.
type Commit struct {
	SHA     string `json:"sha"`
	Message string `json:"message"`
	Author  string `json:"author"`
}

// Manager owns the mirrors.
type Manager struct {
	dir string
	mu  sync.Mutex
	per map[string]*sync.Mutex
}

func NewManager(dir string) (*Manager, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("git"); err != nil {
		return nil, errors.New("git is not installed or not on PATH — Remora needs it to read pipelines")
	}
	return &Manager{dir: dir, per: map[string]*sync.Mutex{}}, nil
}

func (m *Manager) lock(id string) func() {
	m.mu.Lock()
	l, ok := m.per[id]
	if !ok {
		l = &sync.Mutex{}
		m.per[id] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

var safeRef = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)

// ValidateURL rejects URLs git would interpret as options or that use
// dangerous transports.
func ValidateURL(raw string) error {
	if raw == "" {
		return errors.New("repository URL is required")
	}
	if strings.HasPrefix(raw, "-") {
		return errors.New("repository URL cannot start with -")
	}
	if strings.Contains(raw, "::") || strings.HasPrefix(raw, "ext:") || strings.HasPrefix(raw, "fd:") {
		return errors.New("unsupported repository transport")
	}
	if u, err := url.Parse(raw); err == nil && u.User != nil {
		if _, hasPw := u.User.Password(); hasPw {
			return errors.New("don't put credentials in the URL — use the access token field instead")
		}
	}
	return nil
}

// ValidateBranch checks a branch name is safe to pass to git.
func ValidateBranch(b string) error {
	if !safeRef.MatchString(b) || strings.HasPrefix(b, "-") || strings.Contains(b, "..") {
		return fmt.Errorf("invalid branch name %q", b)
	}
	return nil
}

// ValidatePath checks a file path inside the repository.
func ValidatePath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "-") || strings.Contains(p, "..") || strings.Contains(p, "\\") {
		return fmt.Errorf("invalid pipeline path %q — use a relative path like remora.yml or .remora/pipeline.yml", p)
	}
	return nil
}

func (m *Manager) mirror(id string) string { return filepath.Join(m.dir, id+".git") }

// git runs a git command in the mirror with credentials supplied via env.
func (m *Manager) git(ctx context.Context, src Source, stdin io.Reader, extraEnv []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = m.mirror(src.ID)
	cmd.Stdin = stdin
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=echo",
		"GIT_SSH_COMMAND=ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new",
	)
	if src.Token != "" {
		// An extra header via GIT_CONFIG_* env keeps the token out of argv
		// and out of the mirror's config file.
		auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + src.Token))
		cmd.Env = append(cmd.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+auth)
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if src.Token != "" {
			msg = strings.ReplaceAll(msg, src.Token, "***")
		}
		if msg == "" {
			msg = err.Error()
		}
		return out.Bytes(), fmt.Errorf("git %s: %s", args[0], msg)
	}
	return out.Bytes(), nil
}

func (m *Manager) ensure(ctx context.Context, src Source) error {
	dir := m.mirror(src.ID)
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err == nil {
		return nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if _, err := m.git(ctx, src, nil, nil, "init", "--bare", "--quiet"); err != nil {
		os.RemoveAll(dir)
		return err
	}
	return nil
}

func (m *Manager) fetch(ctx context.Context, src Source) error {
	if err := ValidateURL(src.URL); err != nil {
		return err
	}
	if err := ValidateBranch(src.Branch); err != nil {
		return err
	}
	if err := m.ensure(ctx, src); err != nil {
		return err
	}
	_, err := m.git(ctx, src, nil, nil, "fetch", "--quiet", "--force", "--no-tags", "--", src.URL, "+refs/heads/"+src.Branch+":refs/heads/"+src.Branch)
	if err != nil && strings.Contains(err.Error(), "couldn't find remote ref") {
		return fmt.Errorf("branch %q does not exist in %s", src.Branch, src.URL)
	}
	return err
}

// Head fetches the branch and returns its latest commit.
func (m *Manager) Head(ctx context.Context, src Source) (*Commit, error) {
	defer m.lock(src.ID)()
	if err := m.fetch(ctx, src); err != nil {
		return nil, err
	}
	return m.commitInfo(ctx, src, "refs/heads/"+src.Branch)
}

func (m *Manager) commitInfo(ctx context.Context, src Source, rev string) (*Commit, error) {
	out, err := m.git(ctx, src, nil, nil, "log", "-1", "--format=%H%x00%s%x00%an", rev, "--")
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "\x00", 3)
	if len(parts) != 3 {
		return nil, fmt.Errorf("unexpected git log output")
	}
	return &Commit{SHA: parts[0], Message: parts[1], Author: parts[2]}, nil
}

// ReadFile returns a file's content at a commit (fetching first if needed).
func (m *Manager) ReadFile(ctx context.Context, src Source, sha, path string) ([]byte, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	if !isSHA(sha) {
		return nil, fmt.Errorf("invalid commit %q", sha)
	}
	defer m.lock(src.ID)()
	if err := m.ensure(ctx, src); err != nil {
		return nil, err
	}
	out, err := m.git(ctx, src, nil, nil, "cat-file", "blob", sha+":"+path)
	if err != nil {
		if strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), "Not a valid object") || strings.Contains(err.Error(), "path") {
			return nil, ErrFileNotFound
		}
		return nil, err
	}
	return out, nil
}

// CommitFile writes path=content on the branch as a new commit on top of
// baseSHA and pushes it. If the branch head is no longer baseSHA, it returns
// ErrConflict instead of overwriting someone else's change.
func (m *Manager) CommitFile(ctx context.Context, src Source, baseSHA, path string, content []byte, message, authorName, authorEmail string) (*Commit, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	defer m.lock(src.ID)()
	if err := m.fetch(ctx, src); err != nil {
		return nil, err
	}
	head, err := m.commitInfo(ctx, src, "refs/heads/"+src.Branch)
	if err != nil {
		return nil, err
	}
	if baseSHA != "" && head.SHA != baseSHA {
		return nil, ErrConflict
	}

	blobOut, err := m.git(ctx, src, bytes.NewReader(content), nil, "hash-object", "-w", "--stdin")
	if err != nil {
		return nil, err
	}
	blob := strings.TrimSpace(string(blobOut))

	idx, err := os.CreateTemp("", "remora-index-*")
	if err != nil {
		return nil, err
	}
	idx.Close()
	os.Remove(idx.Name()) // git wants to create it
	defer os.Remove(idx.Name())
	idxEnv := []string{"GIT_INDEX_FILE=" + idx.Name()}
	if _, err := m.git(ctx, src, nil, idxEnv, "read-tree", head.SHA); err != nil {
		return nil, err
	}
	if _, err := m.git(ctx, src, nil, idxEnv, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+path); err != nil {
		return nil, err
	}
	treeOut, err := m.git(ctx, src, nil, idxEnv, "write-tree")
	if err != nil {
		return nil, err
	}
	tree := strings.TrimSpace(string(treeOut))

	if authorName == "" {
		authorName = "Remora"
	}
	if authorEmail == "" {
		authorEmail = "remora@localhost"
	}
	who := []string{
		"GIT_AUTHOR_NAME=" + authorName, "GIT_AUTHOR_EMAIL=" + authorEmail,
		"GIT_COMMITTER_NAME=Remora", "GIT_COMMITTER_EMAIL=remora@localhost",
	}
	commitOut, err := m.git(ctx, src, strings.NewReader(message), who, "commit-tree", tree, "-p", head.SHA)
	if err != nil {
		return nil, err
	}
	sha := strings.TrimSpace(string(commitOut))

	// Push with an explicit lease on the old head: never a force push.
	if _, err := m.git(ctx, src, nil, nil, "push", "--quiet", "--force-with-lease=refs/heads/"+src.Branch+":"+head.SHA, "--", src.URL, sha+":refs/heads/"+src.Branch); err != nil {
		if strings.Contains(err.Error(), "stale info") || strings.Contains(err.Error(), "rejected") || strings.Contains(err.Error(), "fetch first") {
			return nil, ErrConflict
		}
		return nil, err
	}
	if _, err := m.git(ctx, src, nil, nil, "update-ref", "refs/heads/"+src.Branch, sha, head.SHA); err != nil {
		return nil, err
	}
	return &Commit{SHA: sha, Message: firstLine(message), Author: authorName}, nil
}

// Archive streams a gzipped tarball of the repository at sha.
func (m *Manager) Archive(ctx context.Context, src Source, sha string, w io.Writer) error {
	if !isSHA(sha) {
		return fmt.Errorf("invalid commit %q", sha)
	}
	unlock := m.lock(src.ID)
	if err := m.ensure(ctx, src); err != nil {
		unlock()
		return err
	}
	// Make sure the commit is present (a build may reference an older sha).
	if _, err := m.git(ctx, src, nil, nil, "cat-file", "-e", sha+"^{commit}"); err != nil {
		if err := m.fetch(ctx, src); err != nil {
			unlock()
			return err
		}
	}
	unlock()

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "archive", "--format=tar.gz", sha)
	cmd.Dir = m.mirror(src.ID)
	cmd.Stdout = w
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git archive: %s", strings.TrimSpace(errb.String()))
	}
	return nil
}

// Remove deletes a pipeline's mirror.
func (m *Manager) Remove(id string) error {
	defer m.lock(id)()
	return os.RemoveAll(m.mirror(id))
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func isSHA(s string) bool { return shaRe.MatchString(s) }

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}

// prRefRe matches the read-only refs hosts publish for pull/merge requests.
var prRefRe = regexp.MustCompile(`^refs/(pull|merge-requests)/[0-9]{1,10}/head$`)

// FetchPullRequest fetches a pull request's head ref (refs/pull/N/head on
// GitHub/Gitea, refs/merge-requests/N/head on GitLab) into the mirror, so its
// commit can be read and archived like any other, and returns that commit.
func (m *Manager) FetchPullRequest(ctx context.Context, src Source, ref string) (*Commit, error) {
	if !prRefRe.MatchString(ref) {
		return nil, fmt.Errorf("not a pull request ref: %q", ref)
	}
	defer m.lock(src.ID)()
	if err := m.ensure(ctx, src); err != nil {
		return nil, err
	}
	local := "refs/remora/" + strings.TrimPrefix(ref, "refs/")
	if _, err := m.git(ctx, src, nil, nil, "fetch", "--quiet", "--force", "--no-tags", "--", src.URL, "+"+ref+":"+local); err != nil {
		return nil, err
	}
	return m.commitInfo(ctx, src, local)
}

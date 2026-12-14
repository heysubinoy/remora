package store

import (
	"time"

	"github.com/heysubinoy/remora/internal/pipeline"
)

// Build statuses.
const (
	BuildQueued    = "queued"
	BuildRunning   = "running"
	BuildBlocked   = "blocked" // only approval-gated jobs remain
	BuildSuccess   = "success"
	BuildFailed    = "failed"
	BuildCancelled = "cancelled"
)

// Job statuses.
const (
	JobWaiting   = "waiting" // dependencies not finished
	JobBlocked   = "blocked" // waiting for approval
	JobQueued    = "queued"  // ready, waiting for a machine
	JobRunning   = "running"
	JobSuccess   = "success"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
	JobSkipped   = "skipped"
)

// JobTerminal reports whether a job status is final.
func JobTerminal(s string) bool {
	switch s {
	case JobSuccess, JobFailed, JobCancelled, JobSkipped:
		return true
	}
	return false
}

// BuildTerminal reports whether a build status is final.
func BuildTerminal(s string) bool {
	switch s {
	case BuildSuccess, BuildFailed, BuildCancelled:
		return true
	}
	return false
}

// Machine kinds.
const (
	MachineAgent = "agent"
	MachineSSH   = "ssh"
)

// Token scopes.
const (
	ScopeAdmin = "admin" // everything
	ScopeWrite = "write" // trigger/cancel/retry builds, edit pipelines; no machines or tokens
	ScopeRead  = "read"  // read-only — safe default for AI agents
)

// ScopeAllows reports whether a token scope covers the required scope.
func ScopeAllows(have, need string) bool {
	rank := map[string]int{ScopeRead: 1, ScopeWrite: 2, ScopeAdmin: 3}
	return rank[have] >= rank[need] && rank[need] > 0
}

type Pipeline struct {
	ID       string `json:"id"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	RepoURL  string `json:"repoUrl"`
	HasToken bool   `json:"hasRepoToken"`
	Branch   string `json:"branch"`
	Path     string `json:"path"`
	LastSHA  string `json:"lastSha"`
	// ReportStatus posts commit statuses to GitHub/GitLab (needs a repo token).
	ReportStatus bool      `json:"reportStatus"`
	HasWebhook   bool      `json:"hasWebhook"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`

	repoToken     []byte // sealed
	webhookSecret []byte // sealed
}

// RepoTokenSealed exposes the encrypted repo token to the repo package.
func (p *Pipeline) RepoTokenSealed() []byte { return p.repoToken }

// WebhookSecretSealed exposes the encrypted webhook secret.
func (p *Pipeline) WebhookSecretSealed() []byte { return p.webhookSecret }

type Build struct {
	ID         string     `json:"id"`
	PipelineID string     `json:"pipelineId"`
	Pipeline   string     `json:"pipeline"` // slug, joined for convenience
	Number     int        `json:"number"`
	Status     string     `json:"status"`
	Trigger    string     `json:"trigger"` // manual, push, api, mcp, retry
	Actor      string     `json:"actor"`
	Branch     string     `json:"branch"`
	SHA        string     `json:"sha"`
	Message    string     `json:"message"`
	Author     string     `json:"author"`
	YAML       string     `json:"-"`
	Error      string     `json:"error,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Jobs       []*Job     `json:"jobs,omitempty"`
	// Pull-request builds.
	PR         int    `json:"pr,omitempty"`
	BaseBranch string `json:"baseBranch,omitempty"`
	Untrusted  bool   `json:"untrusted,omitempty"` // from a fork: needs approval, gets no secrets
}

type Job struct {
	ID          string            `json:"id"`
	BuildID     string            `json:"buildId"`
	Key         string            `json:"key"`
	Name        string            `json:"name"`
	Seq         int               `json:"seq"`
	Status      string            `json:"status"`
	Needs       []string          `json:"needs"`
	RunsOn      []string          `json:"runsOn"`
	Image       string            `json:"image,omitempty"`
	Env         map[string]string `json:"-"`
	Steps       []pipeline.Step   `json:"-"`
	Secrets     []string          `json:"secrets,omitempty"` // names only; values never leave the store except to the assigned machine
	TimeoutSecs int               `json:"timeoutSecs"`
	If          string            `json:"if,omitempty"`
	Approval    bool              `json:"approval"`
	ApprovedBy  string            `json:"approvedBy,omitempty"`
	MachineID   string            `json:"machineId,omitempty"`
	MachineName string            `json:"machineName,omitempty"`
	ExitCode    *int              `json:"exitCode,omitempty"`
	Error       string            `json:"error,omitempty"`
	Cancel      bool              `json:"cancelRequested,omitempty"`
	QueuedAt    *time.Time        `json:"queuedAt,omitempty"`
	StartedAt   *time.Time        `json:"startedAt,omitempty"`
	FinishedAt  *time.Time        `json:"finishedAt,omitempty"`
	HeartbeatAt *time.Time        `json:"-"`
	StepRuns    []*StepRun        `json:"steps"`
}

type StepRun struct {
	Index      int        `json:"index"`
	Name       string     `json:"name"`
	Status     string     `json:"status"` // pending, running, success, failed, skipped, cancelled
	ExitCode   *int       `json:"exitCode,omitempty"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

type Machine struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Kind        string     `json:"kind"`
	Labels      []string   `json:"labels"` // user labels
	AutoLabels  []string   `json:"autoLabels"`
	OS          string     `json:"os"`
	Arch        string     `json:"arch"`
	Hostname    string     `json:"hostname"`
	Version     string     `json:"version"`
	Concurrency int        `json:"concurrency"`
	Paused      bool       `json:"paused"`
	LastSeenAt  *time.Time `json:"lastSeenAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`

	// SSH connector fields
	SSHHost    string `json:"sshHost,omitempty"`
	SSHPort    int    `json:"sshPort,omitempty"`
	SSHUser    string `json:"sshUser,omitempty"`
	SSHHostKey string `json:"sshHostKey,omitempty"` // pinned fingerprint
	sshKey     []byte // sealed private key

	// Derived, filled by the API layer.
	Online      bool         `json:"online"`
	RunningJobs []RunningRef `json:"running"`
}

// SSHKeySealed exposes the encrypted SSH key to the connector.
func (m *Machine) SSHKeySealed() []byte { return m.sshKey }

// AllLabels is what job `runs-on` labels are matched against.
func (m *Machine) AllLabels() []string {
	out := append([]string{}, m.AutoLabels...)
	out = append(out, m.Labels...)
	return append(out, m.Name)
}

// RunningRef points at a job a machine is currently running.
type RunningRef struct {
	JobID    string `json:"jobId"`
	JobName  string `json:"jobName"`
	BuildID  string `json:"buildId"`
	Pipeline string `json:"pipeline"`
	Number   int    `json:"number"`
}

type JoinToken struct {
	ID        string    `json:"id"`
	Labels    []string  `json:"labels"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type APIToken struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Scope      string     `json:"scope"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
}

// Secret is a pipeline secret's metadata. The value is never returned by the API.
type Secret struct {
	Name      string    `json:"name"`
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy"`
}

// Package engine is Remora's scheduler. It turns a pipeline at a commit into
// a build, moves jobs through their states as dependencies finish, hands
// ready jobs to machines, and recovers from machines that disappear.
//
// All state transitions run under one mutex, so concurrent completions never
// evaluate a build from a stale snapshot. The database stays the source of
// truth, so a restarted server picks up exactly where it stopped.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/logs"
	"github.com/heysubinoy/remora/internal/pipeline"
	"github.com/heysubinoy/remora/internal/protocol"
	"github.com/heysubinoy/remora/internal/repo"
	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
)

// Tunables (exported for tests).
var (
	HeartbeatTimeout = 45 * time.Second
	DefaultTimeout   = time.Hour
	ReapInterval     = 10 * time.Second
)

// ErrNotAssigned is returned when a machine reports on a job it doesn't own.
var ErrNotAssigned = errors.New("job is not assigned to this machine")

type Engine struct {
	Store *store.Store
	Logs  *logs.Store
	Repos *repo.Manager
	Box   *secret.Box
	Bus   *events.Bus
	Log   *slog.Logger

	mu     sync.Mutex
	pushMu sync.Mutex     // serializes "branch moved" handling (poller vs webhooks)
	work   *events.Signal // broadcast when jobs become queued or machines change
}

func New(st *store.Store, lg *logs.Store, repos *repo.Manager, box *secret.Box, bus *events.Bus, log *slog.Logger) *Engine {
	return &Engine{Store: st, Logs: lg, Repos: repos, Box: box, Bus: bus, Log: log, work: events.NewSignal()}
}

// Source returns the repository coordinates for a pipeline, decrypting its token.
func (e *Engine) Source(p *store.Pipeline) (repo.Source, error) {
	tok, err := e.Box.Open(p.RepoTokenSealed())
	if err != nil {
		return repo.Source{}, err
	}
	return repo.Source{ID: p.ID, URL: p.RepoURL, Token: tok, Branch: p.Branch}, nil
}

// TriggerOpts describes why and what to build.
type TriggerOpts struct {
	Trigger string // manual, push, api, mcp, retry
	Actor   string
	SHA     string // optional: build this commit instead of the branch head
	YAML    string // optional: use this pipeline definition (retries reuse the snapshot)
	Commit  *repo.Commit

	// Pull requests: build the head commit of branch Branch, which targets
	// BaseBranch. Untrusted (fork) builds wait for approval and get no secrets.
	Branch     string
	PR         int
	BaseBranch string
	Untrusted  bool
}

// Trigger creates a build. Invalid pipeline files still produce a (failed)
// build so the error is visible where people look: the builds list.
func (e *Engine) Trigger(ctx context.Context, p *store.Pipeline, o TriggerOpts) (*store.Build, error) {
	src, err := e.Source(p)
	if err != nil {
		return nil, err
	}
	commit := o.Commit
	if commit == nil {
		if commit, err = e.Repos.Head(ctx, src); err != nil {
			return nil, fmt.Errorf("fetch %s: %w", p.RepoURL, err)
		}
	}
	if o.SHA != "" {
		commit = &repo.Commit{SHA: o.SHA, Message: commit.Message, Author: commit.Author}
	}

	b := &store.Build{
		PipelineID: p.ID, Pipeline: p.Slug, Trigger: o.Trigger, Actor: o.Actor,
		Branch: p.Branch, SHA: commit.SHA, Message: commit.Message, Author: commit.Author,
		Status: store.BuildQueued, PR: o.PR, BaseBranch: o.BaseBranch, Untrusted: o.Untrusted,
	}
	if o.Branch != "" {
		b.Branch = o.Branch
	}
	src2 := []byte(o.YAML)
	if o.YAML == "" {
		src2, err = e.Repos.ReadFile(ctx, src, commit.SHA, p.Path)
		if errors.Is(err, repo.ErrFileNotFound) {
			return e.failedBuild(ctx, b, fmt.Sprintf("%s not found at %s — add it to the repository or open the editor to create it", p.Path, short(commit.SHA)))
		}
		if err != nil {
			return nil, err
		}
	}
	b.YAML = string(src2)
	pl, problems := pipeline.Parse(src2)
	if problems.HasErrors() {
		return e.failedBuild(ctx, b, problems.Err().Error())
	}

	vars := map[string]string{"branch": b.Branch, "trigger": o.Trigger, "sha": commit.SHA, "pipeline": p.Slug}
	t := time.Now().UTC()
	for i, pj := range pl.Jobs {
		env := map[string]string{}
		for k, v := range pl.Env {
			env[k] = v
		}
		for k, v := range pj.Env {
			env[k] = v
		}
		timeout := pj.Timeout
		if timeout == 0 {
			timeout = DefaultTimeout
		}
		j := &store.Job{
			Key: pj.Key, Name: pj.DisplayName(), Seq: i, Needs: pj.Needs, RunsOn: pj.RunsOn,
			Image: pj.Image, Env: env, Steps: pj.Steps, TimeoutSecs: int(timeout.Seconds()),
			If: pj.If, Approval: pj.Approval, Status: store.JobWaiting, Secrets: pj.Secrets,
		}
		if o.Untrusted && len(pj.Needs) == 0 {
			// Code from a fork runs only after a person approves it.
			j.Approval = true
		}
		cond, _ := pipeline.ParseCondition(pj.If) // validated by Parse
		switch {
		case !cond.Eval(vars):
			j.Status = store.JobSkipped
			j.Error = "condition `" + pj.If + "` was false"
			j.FinishedAt = &t
		case len(pj.Needs) == 0 && j.Approval:
			j.Status = store.JobBlocked
		case len(pj.Needs) == 0:
			j.Status = store.JobQueued
			j.QueuedAt = &t
		}
		b.Jobs = append(b.Jobs, j)
	}
	if msg, err := e.missingSecrets(ctx, p.ID, b.Jobs); err != nil {
		return nil, err
	} else if msg != "" {
		b.Jobs = nil
		return e.failedBuild(ctx, b, msg)
	}
	if err := e.Store.CreateBuild(ctx, b); err != nil {
		return nil, err
	}
	e.Log.Info("build created", "pipeline", p.Slug, "number", b.Number, "trigger", o.Trigger, "sha", short(commit.SHA))
	if err := e.Reconcile(ctx, b.ID); err != nil {
		return nil, err
	}
	e.work.Broadcast() // root jobs are queued at creation; wake waiting machines
	return e.Store.GetBuild(ctx, b.ID)
}

func (e *Engine) failedBuild(ctx context.Context, b *store.Build, msg string) (*store.Build, error) {
	t := time.Now().UTC()
	b.Status, b.Error, b.FinishedAt = store.BuildFailed, msg, &t
	if err := e.Store.CreateBuild(ctx, b); err != nil {
		return nil, err
	}
	e.Bus.Publish(events.Event{Type: events.BuildUpdated, PipelineID: b.PipelineID, BuildID: b.ID, Status: b.Status})
	return b, nil
}

// Reconcile advances a build: releases jobs whose dependencies finished,
// skips jobs whose dependencies failed, and recomputes the build status.
func (e *Engine) Reconcile(ctx context.Context, buildID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.reconcileLocked(ctx, buildID)
}

func (e *Engine) reconcileLocked(ctx context.Context, buildID string) error {
	b, err := e.Store.GetBuild(ctx, buildID)
	if err != nil {
		return err
	}
	byKey := map[string]*store.Job{}
	for _, j := range b.Jobs {
		byKey[j.Key] = j
	}
	changed := map[string]*store.Job{}
	queued := false
	now := time.Now().UTC()
	for progress := true; progress; {
		progress = false
		for _, j := range b.Jobs {
			if j.Status != store.JobWaiting {
				continue
			}
			allOK, failedDep := true, ""
			for _, n := range j.Needs {
				d := byKey[n]
				switch d.Status {
				case store.JobSuccess:
				case store.JobFailed, store.JobCancelled, store.JobSkipped:
					failedDep = n
					allOK = false
				default:
					allOK = false
				}
			}
			switch {
			case failedDep != "":
				j.Status = store.JobSkipped
				j.Error = fmt.Sprintf("dependency %q did not succeed", failedDep)
				j.FinishedAt = &now
			case allOK && j.Approval:
				j.Status = store.JobBlocked
			case allOK:
				j.Status = store.JobQueued
				j.QueuedAt = &now
				queued = true
			default:
				continue
			}
			changed[j.ID] = j
			progress = true
		}
	}
	for _, j := range changed {
		if err := e.Store.SaveJobState(ctx, j); err != nil {
			return err
		}
		if store.JobTerminal(j.Status) {
			_ = e.Store.FinishPendingSteps(ctx, j.ID, "skipped")
		}
		e.Bus.Publish(events.Event{Type: events.JobUpdated, PipelineID: b.PipelineID, BuildID: b.ID, JobID: j.ID, Status: j.Status})
	}

	old := b.Status
	dirty := len(changed) > 0
	b.Status = deriveBuildStatus(b.Jobs)
	if b.StartedAt == nil && anyStarted(b.Jobs) {
		b.StartedAt, dirty = &now, true
	}
	if store.BuildTerminal(b.Status) && b.FinishedAt == nil {
		b.FinishedAt, dirty = &now, true
	}
	if b.Status != old || dirty {
		if err := e.Store.UpdateBuildStatus(ctx, b); err != nil {
			return err
		}
	}
	if b.Status != old {
		e.Log.Info("build status", "pipeline", b.Pipeline, "number", b.Number, "status", b.Status)
	}
	e.Bus.Publish(events.Event{Type: events.BuildUpdated, PipelineID: b.PipelineID, BuildID: b.ID, Status: b.Status})
	if queued {
		e.work.Broadcast()
	}
	return nil
}

func anyStarted(jobs []*store.Job) bool {
	for _, j := range jobs {
		if j.StartedAt != nil {
			return true
		}
	}
	return false
}

func deriveBuildStatus(jobs []*store.Job) string {
	if len(jobs) == 0 {
		return store.BuildSuccess
	}
	var running, queued, blocked, waiting, failed, cancelled, started int
	for _, j := range jobs {
		switch j.Status {
		case store.JobRunning:
			running++
		case store.JobQueued:
			queued++
		case store.JobBlocked:
			blocked++
		case store.JobWaiting:
			waiting++
		case store.JobFailed:
			failed++
		case store.JobCancelled:
			cancelled++
		}
		if j.StartedAt != nil {
			started++
		}
	}
	switch {
	case running+queued+blocked+waiting == 0 && failed > 0:
		return store.BuildFailed
	case running+queued+blocked+waiting == 0 && cancelled > 0:
		return store.BuildCancelled
	case running+queued+blocked+waiting == 0:
		return store.BuildSuccess
	case running == 0 && queued == 0 && blocked > 0:
		return store.BuildBlocked
	case running > 0 || started > 0:
		return store.BuildRunning
	default:
		return store.BuildQueued
	}
}

// Cancel stops a build: unstarted jobs are cancelled immediately, running
// jobs are signalled through their next heartbeat.
func (e *Engine) Cancel(ctx context.Context, buildID, actor string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	b, err := e.Store.GetBuild(ctx, buildID)
	if err != nil {
		return err
	}
	if store.BuildTerminal(b.Status) {
		return fmt.Errorf("build #%d already finished (%s)", b.Number, b.Status)
	}
	now := time.Now().UTC()
	for _, j := range b.Jobs {
		switch {
		case j.Status == store.JobRunning:
			j.Cancel = true
			e.Logs.System(j.ID, "cancellation requested by %s", actor)
		case !store.JobTerminal(j.Status):
			j.Status = store.JobCancelled
			j.Error = "cancelled by " + actor
			j.FinishedAt = &now
			_ = e.Store.FinishPendingSteps(ctx, j.ID, "cancelled")
		default:
			continue
		}
		if err := e.Store.SaveJobState(ctx, j); err != nil {
			return err
		}
	}
	return e.reconcileLocked(ctx, buildID)
}

// Approve releases an approval-gated job.
func (e *Engine) Approve(ctx context.Context, jobID, actor string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	j, err := e.Store.GetJob(ctx, jobID)
	if err != nil {
		return err
	}
	if j.Status != store.JobBlocked {
		return fmt.Errorf("job %q is not waiting for approval (status %s)", j.Key, j.Status)
	}
	now := time.Now().UTC()
	j.Status, j.ApprovedBy, j.QueuedAt = store.JobQueued, actor, &now
	if err := e.Store.SaveJobState(ctx, j); err != nil {
		return err
	}
	e.Logs.System(j.ID, "approved by %s", actor)
	e.work.Broadcast()
	return e.reconcileLocked(ctx, j.BuildID)
}

// Retry starts a new build from the same commit and pipeline snapshot.
func (e *Engine) Retry(ctx context.Context, buildID, actor string) (*store.Build, error) {
	b, err := e.Store.GetBuild(ctx, buildID)
	if err != nil {
		return nil, err
	}
	p, err := e.Store.GetPipeline(ctx, b.PipelineID)
	if err != nil {
		return nil, err
	}
	return e.Trigger(ctx, p, TriggerOpts{
		Trigger: "retry", Actor: actor, SHA: b.SHA, YAML: b.YAML,
		Branch: b.Branch, PR: b.PR, BaseBranch: b.BaseBranch, Untrusted: b.Untrusted,
		Commit: &repo.Commit{SHA: b.SHA, Message: b.Message, Author: b.Author},
	})
}

// ---------- machine side ----------

// WakeMachines nudges long-polling machines (e.g. after unpausing).
func (e *Engine) WakeMachines() { e.work.Broadcast() }

// Lease blocks up to wait for a job this machine can run.
func (e *Engine) Lease(ctx context.Context, m *store.Machine, wait time.Duration) (*protocol.Assignment, error) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		signal := e.work.C() // grab before checking, so no wakeup is missed
		a, err := e.tryLease(ctx, m)
		if err != nil || a != nil {
			return a, err
		}
		select {
		case <-signal:
		case <-deadline.C:
			return nil, nil
		case <-ctx.Done():
			return nil, nil
		}
	}
}

func (e *Engine) tryLease(ctx context.Context, m *store.Machine) (*protocol.Assignment, error) {
	fresh, err := e.Store.GetMachine(ctx, m.ID) // pause/labels may have changed
	if err != nil {
		return nil, err
	}
	fresh.AutoLabels = m.AutoLabels
	if fresh.Paused {
		return nil, nil
	}
	n, err := e.Store.CountRunning(ctx, m.ID)
	if err != nil || n >= fresh.Concurrency {
		return nil, err
	}
	j, err := e.Store.Lease(ctx, fresh)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b, err := e.Store.GetBuild(ctx, j.BuildID)
	if err != nil {
		return nil, err
	}
	e.Logs.System(j.ID, "job %q picked up by %s", j.Key, fresh.Name)
	e.Bus.Publish(events.Event{Type: events.JobUpdated, PipelineID: b.PipelineID, BuildID: b.ID, JobID: j.ID, Status: j.Status})
	e.Bus.Publish(events.Event{Type: events.MachineUpdated, MachineID: m.ID})
	if err := e.Reconcile(ctx, b.ID); err != nil {
		return nil, err
	}
	return e.assignment(ctx, b, j), nil
}

func (e *Engine) assignment(ctx context.Context, b *store.Build, j *store.Job) *protocol.Assignment {
	env := map[string]string{}
	for k, v := range j.Env {
		env[k] = v
	}
	// Built-in variables (always win, so pipelines can rely on them).
	env["CI"] = "true"
	env["REMORA"] = "true"
	env["REMORA_PIPELINE"] = b.Pipeline
	env["REMORA_BUILD_NUMBER"] = fmt.Sprint(b.Number)
	env["REMORA_BUILD_ID"] = b.ID
	env["REMORA_JOB"] = j.Key
	env["REMORA_BRANCH"] = b.Branch
	env["REMORA_SHA"] = b.SHA
	env["REMORA_TRIGGER"] = b.Trigger
	if b.PR > 0 {
		env["REMORA_PR"] = fmt.Sprint(b.PR)
		env["REMORA_BASE_BRANCH"] = b.BaseBranch
	}
	secrets := e.secretsFor(ctx, b, j)

	steps := make([]protocol.Step, len(j.Steps))
	for i, s := range j.Steps {
		steps[i] = protocol.Step{Name: s.Label(), Run: s.Run, Env: s.Env, Timeout: s.Timeout}
	}
	return &protocol.Assignment{
		JobID: j.ID, JobKey: j.Key, BuildID: b.ID, BuildNumber: b.Number, Pipeline: b.Pipeline,
		Branch: b.Branch, SHA: b.SHA, Image: j.Image, Env: env, Steps: steps,
		Timeout: time.Duration(j.TimeoutSecs) * time.Second, HasSource: b.SHA != "",
		Secrets: secrets,
	}
}

// owned loads a job and checks it is running on machine m.
func (e *Engine) owned(ctx context.Context, jobID string, m *store.Machine) (*store.Job, error) {
	j, err := e.Store.GetJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	if j.MachineID != m.ID || j.Status != store.JobRunning {
		return nil, ErrNotAssigned
	}
	return j, nil
}

// AppendLog stores output reported by a machine.
func (e *Engine) AppendLog(ctx context.Context, jobID string, m *store.Machine, data []byte) error {
	if _, err := e.owned(ctx, jobID, m); err != nil {
		return err
	}
	return e.Logs.Append(jobID, data)
}

// StepUpdate records a step transition.
func (e *Engine) StepUpdate(ctx context.Context, jobID string, m *store.Machine, u protocol.StepUpdate) error {
	j, err := e.owned(ctx, jobID, m)
	if err != nil {
		return err
	}
	if u.Index < 0 || u.Index >= len(j.Steps) {
		return fmt.Errorf("step %d out of range", u.Index)
	}
	switch u.Status {
	case "running", "success", "failed", "cancelled":
	default:
		return fmt.Errorf("invalid step status %q", u.Status)
	}
	if err := e.Store.SetStep(ctx, jobID, u.Index, u.Status, u.ExitCode); err != nil {
		return err
	}
	b, _ := e.Store.GetBuild(ctx, j.BuildID)
	if b != nil {
		e.Bus.Publish(events.Event{Type: events.JobUpdated, PipelineID: b.PipelineID, BuildID: j.BuildID, JobID: j.ID, Status: j.Status})
	}
	return nil
}

// Heartbeat keeps a job alive and tells the machine whether to cancel it.
func (e *Engine) Heartbeat(ctx context.Context, jobID string, m *store.Machine) (bool, error) {
	j, err := e.owned(ctx, jobID, m)
	if err != nil {
		return false, err
	}
	// Server-side timeout backstop, in case the machine's own timer is broken.
	if j.StartedAt != nil && time.Since(*j.StartedAt) > time.Duration(j.TimeoutSecs)*time.Second+time.Minute && !j.Cancel {
		e.mu.Lock()
		j.Cancel = true
		_ = e.Store.SaveJobState(ctx, j)
		e.mu.Unlock()
		e.Logs.System(j.ID, "job exceeded its %ds timeout", j.TimeoutSecs)
	}
	return e.Store.Heartbeat(ctx, jobID)
}

// Complete records a job's final result and advances the build.
func (e *Engine) Complete(ctx context.Context, jobID string, m *store.Machine, r protocol.CompleteRequest) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	j, err := e.owned(ctx, jobID, m)
	if err != nil {
		return err
	}
	switch r.Status {
	case store.JobSuccess, store.JobFailed, store.JobCancelled:
	default:
		return fmt.Errorf("invalid final status %q", r.Status)
	}
	now := time.Now().UTC()
	j.Status, j.ExitCode, j.Error, j.FinishedAt = r.Status, r.ExitCode, truncate(r.Error, 2000), &now
	if err := e.Store.SaveJobState(ctx, j); err != nil {
		return err
	}
	stepStatus := "failed"
	if r.Status == store.JobCancelled {
		stepStatus = "cancelled"
	}
	_ = e.Store.FinishPendingSteps(ctx, j.ID, stepStatus)
	e.Logs.Forget(j.ID)
	e.Bus.Publish(events.Event{Type: events.MachineUpdated, MachineID: m.ID})
	e.work.Broadcast() // the machine has a free slot again
	return e.reconcileLocked(ctx, j.BuildID)
}

// ---------- background loops ----------

// Run starts the reaper and the push poller; it returns when ctx is done.
func (e *Engine) Run(ctx context.Context, pollEvery time.Duration) {
	e.recover(ctx)
	reap := time.NewTicker(ReapInterval)
	defer reap.Stop()
	var poll <-chan time.Time
	if pollEvery > 0 {
		t := time.NewTicker(pollEvery)
		defer t.Stop()
		poll = t.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-reap.C:
			e.reap(ctx)
		case <-poll:
			e.pollRepos(ctx)
		}
	}
}

// recover re-evaluates every unfinished build after a restart.
func (e *Engine) recover(ctx context.Context) {
	ids, err := e.Store.ActiveBuildIDs(ctx)
	if err != nil {
		e.Log.Error("recover builds", "err", err)
		return
	}
	for _, id := range ids {
		if err := e.Reconcile(ctx, id); err != nil {
			e.Log.Error("recover build", "build", id, "err", err)
		}
	}
	if len(ids) > 0 {
		e.Log.Info("resumed unfinished builds", "count", len(ids))
	}
}

// reap fails jobs whose machine stopped heart-beating.
func (e *Engine) reap(ctx context.Context) {
	stale, err := e.Store.StaleJobs(ctx, time.Now().Add(-HeartbeatTimeout))
	if err != nil {
		e.Log.Error("reap", "err", err)
		return
	}
	for _, j := range stale {
		e.mu.Lock()
		now := time.Now().UTC()
		if j.Cancel {
			j.Status, j.Error = store.JobCancelled, "cancelled (machine did not confirm)"
		} else {
			j.Status = store.JobFailed
			j.Error = fmt.Sprintf("machine %s stopped responding for %s", orName(j.MachineName), HeartbeatTimeout)
		}
		j.FinishedAt = &now
		if err := e.Store.SaveJobState(ctx, j); err == nil {
			_ = e.Store.FinishPendingSteps(ctx, j.ID, "failed")
			e.Logs.System(j.ID, "%s", j.Error)
			e.Log.Warn("reaped job", "job", j.ID, "machine", j.MachineName)
			_ = e.reconcileLocked(ctx, j.BuildID)
		}
		e.mu.Unlock()
	}
}

func orName(n string) string {
	if n == "" {
		return "(deleted)"
	}
	return n
}

// pollRepos checks every pipeline for new commits. Polling works with any Git
// host; webhooks make it instant and call the same Push path.
func (e *Engine) pollRepos(ctx context.Context) {
	ps, err := e.Store.ListPipelines(ctx)
	if err != nil {
		return
	}
	for _, p := range ps {
		if ctx.Err() != nil {
			return
		}
		if _, _, err := e.Push(ctx, p, false); err != nil {
			e.Log.Debug("poll", "pipeline", p.Slug, "err", err)
		}
	}
}

// Push handles "the branch may have moved": it fetches the branch head and,
// if it is a commit Remora hasn't seen and the pipeline builds on push,
// starts a build. It returns the build (nil if none) and a short reason
// suitable for a webhook response.
//
// Calls are serialized and compare against the stored last-seen commit, so a
// webhook and the poller noticing the same push produce one build.
func (e *Engine) Push(ctx context.Context, p *store.Pipeline, fromWebhook bool) (*store.Build, string, error) {
	e.pushMu.Lock()
	defer e.pushMu.Unlock()
	p, err := e.Store.GetPipeline(ctx, p.ID) // fresh last_sha
	if err != nil {
		return nil, "", err
	}
	src, err := e.Source(p)
	if err != nil {
		return nil, "", err
	}
	head, err := e.Repos.Head(ctx, src)
	if err != nil {
		return nil, "", err
	}
	if head.SHA == p.LastSHA {
		return nil, "already seen " + short(head.SHA), nil
	}
	first := p.LastSHA == ""
	if err := e.Store.SetPipelineLastSHA(ctx, p.ID, head.SHA); err != nil {
		return nil, "", err
	}
	if first && !fromWebhook {
		return nil, "recorded " + short(head.SHA) + " as the starting point", nil // don't build history on import
	}
	data, err := e.Repos.ReadFile(ctx, src, head.SHA, p.Path)
	if errors.Is(err, repo.ErrFileNotFound) {
		return nil, p.Path + " not found at " + short(head.SHA), nil
	}
	if err != nil {
		return nil, "", err
	}
	pl, problems := pipeline.Parse(data)
	// Webhooks and polling both report trigger "push", so `if: trigger == "push"`
	// means the same thing however the push was noticed.
	opts := TriggerOpts{Trigger: "push", Actor: head.Author, Commit: head}
	if pl == nil || pl.On.Push == nil {
		if problems.HasErrors() {
			// Surface broken pipeline files pushed to the branch.
			b, err := e.Trigger(ctx, p, opts)
			return b, "pipeline file has errors", err
		}
		return nil, "the pipeline has no `on: push` trigger", nil
	}
	if len(pl.On.Push.Branches) > 0 && !contains(pl.On.Push.Branches, p.Branch) {
		return nil, "`on: push` doesn't include " + p.Branch, nil
	}
	b, err := e.Trigger(ctx, p, opts)
	if err != nil {
		return nil, "", err
	}
	return b, fmt.Sprintf("started build #%d", b.Number), nil
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// SplitLabels normalizes a comma/space separated label list.
func SplitLabels(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		f = strings.ToLower(strings.TrimSpace(f))
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// missingSecrets explains which secrets jobs need that the pipeline doesn't
// have, so the build fails up front instead of mid-run.
func (e *Engine) missingSecrets(ctx context.Context, pipelineID string, jobs []*store.Job) (string, error) {
	var names []string
	for _, j := range jobs {
		if j.Status != store.JobSkipped {
			names = append(names, j.Secrets...)
		}
	}
	if len(names) == 0 {
		return "", nil
	}
	have, err := e.Store.SealedSecrets(ctx, pipelineID, names)
	if err != nil {
		return "", err
	}
	var missing []string
	for _, j := range jobs {
		for _, s := range j.Secrets {
			if _, ok := have[s]; !ok && j.Status != store.JobSkipped {
				missing = append(missing, fmt.Sprintf("%s (job %s)", s, j.Key))
			}
		}
	}
	if len(missing) == 0 {
		return "", nil
	}
	return "secrets not set: " + strings.Join(missing, ", ") + " — add them in the pipeline's Settings → Secrets", nil
}

// secretsFor decrypts the secrets a job asked for. Builds of untrusted code
// (pull requests from forks) never receive them.
func (e *Engine) secretsFor(ctx context.Context, b *store.Build, j *store.Job) map[string]string {
	if len(j.Secrets) == 0 {
		return nil
	}
	if b.Untrusted {
		e.Logs.System(j.ID, "secrets withheld: this build runs code from a fork (%s)", strings.Join(j.Secrets, ", "))
		return nil
	}
	sealed, err := e.Store.SealedSecrets(ctx, b.PipelineID, j.Secrets)
	if err != nil {
		e.Log.Error("load secrets", "job", j.ID, "err", err)
	}
	out := make(map[string]string, len(j.Secrets))
	for _, name := range j.Secrets {
		v, ok := sealed[name]
		if !ok {
			e.Logs.System(j.ID, "secret %s is no longer set; the job runs without it", name)
			continue
		}
		plain, err := e.Box.Open(v)
		if err != nil {
			e.Logs.System(j.ID, "secret %s could not be decrypted (was the server key changed?)", name)
			continue
		}
		out[name] = plain
	}
	return out
}

// PullRequest describes a pull/merge request event.
type PullRequest struct {
	Number     int
	Title      string
	Author     string
	HeadSHA    string
	HeadBranch string
	BaseBranch string
	Fork       bool
	Ref        string // refs/pull/N/head or refs/merge-requests/N/head
}

// BuildPullRequest builds a pull request's head commit when the pipeline file
// at that commit has `on: pull_request` covering the target branch.
// Pull requests from forks are untrusted: their first jobs wait for approval
// and no job receives secrets. Repeated events for the same head commit
// return the existing build.
func (e *Engine) BuildPullRequest(ctx context.Context, p *store.Pipeline, pr PullRequest) (*store.Build, string, error) {
	e.pushMu.Lock()
	defer e.pushMu.Unlock()
	if prev, err := e.Store.FindBuild(ctx, p.ID, pr.HeadSHA, "pull_request"); err == nil {
		return nil, fmt.Sprintf("already built %s as #%d", short(pr.HeadSHA), prev.Number), nil
	}
	src, err := e.Source(p)
	if err != nil {
		return nil, "", err
	}
	head, err := e.Repos.FetchPullRequest(ctx, src, pr.Ref)
	if err != nil {
		return nil, "", err
	}
	if head.SHA != pr.HeadSHA {
		return nil, "head moved on to " + short(head.SHA) + "; that push has its own event", nil
	}
	data, err := e.Repos.ReadFile(ctx, src, head.SHA, p.Path)
	if errors.Is(err, repo.ErrFileNotFound) {
		return nil, p.Path + " not found in the pull request", nil
	}
	if err != nil {
		return nil, "", err
	}
	opts := TriggerOpts{
		Trigger: "pull_request", Actor: pr.Author,
		Commit: &repo.Commit{SHA: head.SHA, Message: pr.Title, Author: pr.Author},
		Branch: pr.HeadBranch, PR: pr.Number, BaseBranch: pr.BaseBranch, Untrusted: pr.Fork,
	}
	if opts.Commit.Message == "" {
		opts.Commit.Message = head.Message
	}
	pl, problems := pipeline.Parse(data)
	if problems.HasErrors() {
		b, err := e.Trigger(ctx, p, opts) // a failed build shows the errors on the PR
		return b, "pipeline file has errors", err
	}
	if pl.On.PullRequest == nil {
		return nil, "the pipeline has no `on: pull_request` trigger", nil
	}
	targets := pl.On.PullRequest.Branches
	if len(targets) == 0 {
		targets = []string{p.Branch}
	}
	if !contains(targets, pr.BaseBranch) {
		return nil, "`on: pull_request` doesn't include pull requests into " + pr.BaseBranch, nil
	}
	b, err := e.Trigger(ctx, p, opts)
	if err != nil {
		return nil, "", err
	}
	reason := fmt.Sprintf("started build #%d for pull request #%d", b.Number, pr.Number)
	if n := e.cancelSuperseded(ctx, p.ID, pr.Number, b); n > 0 {
		reason += fmt.Sprintf(", cancelled %d older build(s) of it", n)
	}
	if pr.Fork {
		reason += " (from a fork: waiting for approval, no secrets)"
	}
	return b, reason, nil
}

// cancelSuperseded cancels unfinished builds of the same pull request that
// are older than b: once a PR has a new head commit, results for its old
// commits are noise, and they hold machines the new build needs.
func (e *Engine) cancelSuperseded(ctx context.Context, pipelineID string, pr int, b *store.Build) int {
	active, err := e.Store.ActivePRBuilds(ctx, pipelineID, pr)
	if err != nil {
		e.Log.Error("find superseded builds", "err", err)
		return 0
	}
	n := 0
	for _, old := range active {
		if old.Number >= b.Number {
			continue
		}
		if err := e.Cancel(ctx, old.ID, fmt.Sprintf("remora (superseded by #%d)", b.Number)); err == nil {
			n++
		}
	}
	return n
}

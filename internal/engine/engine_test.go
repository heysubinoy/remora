package engine_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/logs"
	"github.com/heysubinoy/remora/internal/protocol"
	"github.com/heysubinoy/remora/internal/repo"
	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
)

type env struct {
	t    *testing.T
	e    *engine.Engine
	p    *store.Pipeline
	repo string
	ctx  context.Context
}

func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	run("init", "--quiet", "--initial-branch=main")
	run("config", "receive.denyCurrentBranch", "updateInstead")
	for name, content := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(content), 0o644)
	}
	run("add", ".")
	run("commit", "--quiet", "-m", "init")
	return dir
}

func setup(t *testing.T, yml string) *env {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	lg, _ := logs.New(filepath.Join(dir, "logs"))
	repos, err := repo.NewManager(filepath.Join(dir, "repos"))
	if err != nil {
		t.Skip("git not available:", err)
	}
	box, _ := secret.LoadBox("", filepath.Join(dir, "key"))
	e := engine.New(st, lg, repos, box, events.NewBus(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := gitRepo(t, map[string]string{"remora.yml": yml, "hello.txt": "hi\n"})
	p := &store.Pipeline{Name: "app", Slug: "app", RepoURL: r, Branch: "main", Path: "remora.yml"}
	if err := st.CreatePipeline(context.Background(), p, nil); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, e: e, p: p, repo: r, ctx: context.Background()}
}

func (v *env) machine(name string, labels ...string) *store.Machine {
	m := &store.Machine{Name: name, Kind: store.MachineAgent, Labels: labels, Concurrency: 4}
	if err := v.e.Store.CreateMachine(v.ctx, m, secret.Hash(secret.NewToken("rma_")), nil); err != nil {
		v.t.Fatal(err)
	}
	return m
}

func (v *env) statuses(buildID string) map[string]string {
	b, err := v.e.Store.GetBuild(v.ctx, buildID)
	if err != nil {
		v.t.Fatal(err)
	}
	out := map[string]string{"_build": b.Status}
	for _, j := range b.Jobs {
		out[j.Key] = j.Status
	}
	return out
}

func (v *env) lease(m *store.Machine) *protocol.Assignment {
	a, err := v.e.Lease(v.ctx, m, 10*time.Millisecond)
	if err != nil {
		v.t.Fatal(err)
	}
	return a
}

func (v *env) finish(m *store.Machine, a *protocol.Assignment, status string) {
	if err := v.e.Complete(v.ctx, a.JobID, m, protocol.CompleteRequest{Status: status}); err != nil {
		v.t.Fatal(err)
	}
}

func expect(t *testing.T, got map[string]string, want map[string]string) {
	t.Helper()
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %q, want %q (all: %v)", k, got[k], w, got)
		}
	}
}

const diamond = `version: 1
env: { GLOBAL: "1" }
jobs:
  lint:  { steps: [echo lint] }
  test:  { env: { LOCAL: "2" }, steps: [echo test] }
  build: { needs: [lint, test], steps: [echo build] }
  deploy:
    needs: build
    approval: required
    steps: [echo deploy]
  docs:
    if: branch == "release"
    steps: [echo docs]
`

func TestDAGProgression(t *testing.T) {
	v := setup(t, diamond)
	m := v.machine("m1")
	b, err := v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Number != 1 || len(b.SHA) != 40 {
		t.Fatalf("build number %d sha %q", b.Number, b.SHA)
	}
	expect(t, v.statuses(b.ID), map[string]string{"_build": "queued", "lint": "queued", "test": "queued", "build": "waiting", "deploy": "waiting", "docs": "skipped"})

	a1 := v.lease(m)
	a2 := v.lease(m)
	if a1 == nil || a2 == nil || a1.JobKey != "lint" || a2.JobKey != "test" {
		t.Fatalf("lease order wrong: %+v %+v", a1, a2)
	}
	if a2.Env["GLOBAL"] != "1" || a2.Env["LOCAL"] != "2" || a2.Env["REMORA_JOB"] != "test" || a2.Env["CI"] != "true" {
		t.Errorf("env not merged: %v", a2.Env)
	}
	if v.lease(m) != nil {
		t.Fatal("build must not be leasable before its needs finish")
	}
	expect(t, v.statuses(b.ID), map[string]string{"_build": "running"})

	v.finish(m, a1, "success")
	expect(t, v.statuses(b.ID), map[string]string{"build": "waiting"})
	v.finish(m, a2, "success")
	expect(t, v.statuses(b.ID), map[string]string{"build": "queued"})

	a3 := v.lease(m)
	v.finish(m, a3, "success")
	expect(t, v.statuses(b.ID), map[string]string{"deploy": "blocked", "_build": "blocked"})

	bb, _ := v.e.Store.GetBuild(v.ctx, b.ID)
	var deployID string
	for _, j := range bb.Jobs {
		if j.Key == "deploy" {
			deployID = j.ID
		}
	}
	if err := v.e.Approve(v.ctx, deployID, "alice"); err != nil {
		t.Fatal(err)
	}
	a4 := v.lease(m)
	if a4 == nil || a4.JobKey != "deploy" {
		t.Fatalf("deploy not leasable after approval: %+v", a4)
	}
	v.finish(m, a4, "success")
	got := v.statuses(b.ID)
	expect(t, got, map[string]string{"_build": "success", "deploy": "success", "docs": "skipped"})
}

func TestFailureSkipsDependents(t *testing.T) {
	v := setup(t, diamond)
	m := v.machine("m1")
	b, _ := v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	a1, a2 := v.lease(m), v.lease(m)
	v.finish(m, a1, "failed")
	expect(t, v.statuses(b.ID), map[string]string{"build": "skipped", "deploy": "skipped", "_build": "running"})
	v.finish(m, a2, "success")
	expect(t, v.statuses(b.ID), map[string]string{"_build": "failed"})
}

func TestLabelsRouteJobs(t *testing.T) {
	v := setup(t, "version: 1\njobs:\n  gpu:\n    runs-on: [linux, gpu]\n    steps: [nvidia-smi]\n")
	plain := v.machine("plain", "linux")
	gpu := v.machine("big", "linux", "gpu")
	v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	if v.lease(plain) != nil {
		t.Fatal("machine without gpu label must not get the job")
	}
	if a := v.lease(gpu); a == nil {
		t.Fatal("gpu machine should get the job")
	}
}

func TestMachineNameIsALabel(t *testing.T) {
	v := setup(t, "version: 1\njobs:\n  a:\n    runs-on: big\n    steps: [x]\n")
	other := v.machine("small")
	big := v.machine("big")
	v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	if v.lease(other) != nil || v.lease(big) == nil {
		t.Fatal("runs-on: <machine name> should target exactly that machine")
	}
}

func TestPausedMachineGetsNothing(t *testing.T) {
	v := setup(t, "version: 1\njobs:\n  a: { steps: [x] }\n")
	m := v.machine("m")
	m.Paused = true
	v.e.Store.UpdateMachineSettings(v.ctx, m)
	v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	if v.lease(m) != nil {
		t.Fatal("paused machine leased a job")
	}
}

func TestConcurrencyLimit(t *testing.T) {
	v := setup(t, "version: 1\njobs:\n  a: { steps: [x] }\n  b: { steps: [x] }\n")
	m := v.machine("m")
	m.Concurrency = 1
	v.e.Store.UpdateMachineSettings(v.ctx, m)
	v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	a := v.lease(m)
	if a == nil || v.lease(m) != nil {
		t.Fatal("concurrency 1 must allow exactly one running job")
	}
	v.finish(m, a, "success")
	if v.lease(m) == nil {
		t.Fatal("slot should free up after completion")
	}
}

func TestCancel(t *testing.T) {
	v := setup(t, diamond)
	m := v.machine("m")
	b, _ := v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	a := v.lease(m)
	if err := v.e.Cancel(v.ctx, b.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	expect(t, v.statuses(b.ID), map[string]string{"test": "cancelled", "build": "cancelled", a.JobKey: "running"})
	cancel, err := v.e.Heartbeat(v.ctx, a.JobID, m)
	if err != nil || !cancel {
		t.Fatalf("heartbeat should request cancel: %v %v", cancel, err)
	}
	v.finish(m, a, "cancelled")
	expect(t, v.statuses(b.ID), map[string]string{"_build": "cancelled"})
}

func TestOnlyAssignedMachineCanReport(t *testing.T) {
	v := setup(t, "version: 1\njobs:\n  a: { steps: [x] }\n")
	m1, m2 := v.machine("m1"), v.machine("m2")
	v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	a := v.lease(m1)
	if err := v.e.Complete(v.ctx, a.JobID, m2, protocol.CompleteRequest{Status: "success"}); err != engine.ErrNotAssigned {
		t.Fatalf("other machine completed the job: %v", err)
	}
	if err := v.e.AppendLog(v.ctx, a.JobID, m2, []byte("x")); err != engine.ErrNotAssigned {
		t.Fatalf("other machine wrote logs: %v", err)
	}
}

func TestReaperFailsSilentMachines(t *testing.T) {
	old := engine.HeartbeatTimeout
	engine.HeartbeatTimeout = 50 * time.Millisecond
	defer func() { engine.HeartbeatTimeout = old }()
	old2 := engine.ReapInterval
	engine.ReapInterval = 20 * time.Millisecond
	defer func() { engine.ReapInterval = old2 }()

	v := setup(t, "version: 1\njobs:\n  a: { steps: [x] }\n  b: { needs: a, steps: [x] }\n")
	m := v.machine("m")
	b, _ := v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	v.lease(m)
	ctx, cancel := context.WithCancel(v.ctx)
	defer cancel()
	go v.e.Run(ctx, 0)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if v.statuses(b.ID)["_build"] == "failed" {
			expect(t, v.statuses(b.ID), map[string]string{"a": "failed", "b": "skipped"})
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("job never reaped: %v", v.statuses(b.ID))
}

func TestInvalidPipelineMakesFailedBuild(t *testing.T) {
	v := setup(t, "version: 1\njobs:\n  a:\n    needs: ghost\n    steps: [x]\n")
	b, err := v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != "failed" || b.Error == "" {
		t.Fatalf("want failed build with error, got %s %q", b.Status, b.Error)
	}
}

func TestRetryReusesSnapshot(t *testing.T) {
	v := setup(t, "version: 1\njobs:\n  a: { steps: [x] }\n")
	b1, _ := v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	b2, err := v.e.Retry(v.ctx, b1.ID, "me")
	if err != nil {
		t.Fatal(err)
	}
	if b2.Number != 2 || b2.SHA != b1.SHA || b2.Trigger != "retry" {
		t.Fatalf("retry: number=%d sha=%s trigger=%s", b2.Number, b2.SHA, b2.Trigger)
	}
}

func TestCommitFileConflict(t *testing.T) {
	v := setup(t, "version: 1\njobs:\n  a: { steps: [x] }\n")
	src, _ := v.e.Source(v.p)
	head, err := v.e.Repos.Head(v.ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	newYML := "version: 1\njobs:\n  b: { steps: [y] }\n"
	c, err := v.e.Repos.CommitFile(v.ctx, src, head.SHA, "remora.yml", []byte(newYML), "edit", "alice", "a@x")
	if err != nil {
		t.Fatal(err)
	}
	got, err := v.e.Repos.ReadFile(v.ctx, src, c.SHA, "remora.yml")
	if err != nil || string(got) != newYML {
		t.Fatalf("read back: %q %v", got, err)
	}
	// The upstream repo really has the commit (pushed, not just local).
	out, _ := exec.Command("git", "-C", v.repo, "log", "-1", "--format=%an %s").Output()
	if string(out) != "alice edit\n" {
		t.Errorf("upstream head = %q", out)
	}
	// Editing from the stale base must be refused, not overwrite.
	if _, err := v.e.Repos.CommitFile(v.ctx, src, head.SHA, "remora.yml", []byte(newYML), "stale", "bob", ""); err != repo.ErrConflict {
		t.Fatalf("stale edit: want ErrConflict, got %v", err)
	}
}

func TestRecoverAfterRestart(t *testing.T) {
	v := setup(t, "version: 1\njobs:\n  a: { steps: [x] }\n  b: { needs: a, steps: [x] }\n")
	m := v.machine("m")
	b, _ := v.e.Trigger(v.ctx, v.p, engine.TriggerOpts{Trigger: "manual"})
	a := v.lease(m)
	// Simulate a server restart between job completion and reconciliation by
	// marking the job done directly in the store.
	j, _ := v.e.Store.GetJob(v.ctx, a.JobID)
	j.Status = store.JobSuccess
	now := time.Now()
	j.FinishedAt = &now
	v.e.Store.SaveJobState(v.ctx, j)
	expect(t, v.statuses(b.ID), map[string]string{"b": "waiting"})

	ctx, cancel := context.WithCancel(v.ctx)
	go v.e.Run(ctx, 0) // recover() runs first
	time.Sleep(200 * time.Millisecond)
	cancel()
	expect(t, v.statuses(b.ID), map[string]string{"b": "queued"})
}

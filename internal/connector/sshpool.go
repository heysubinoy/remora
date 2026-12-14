// Package connector runs machines that Remora drives itself, without an
// agent installed: today SSH hosts. Each machine gets a loop that leases jobs
// through the same scheduler path as agents.
package connector

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/protocol"
	"github.com/heysubinoy/remora/internal/runner"
	"github.com/heysubinoy/remora/internal/store"
	"github.com/heysubinoy/remora/internal/version"
)

// SSHPool supervises one worker per SSH machine.
type SSHPool struct {
	E   *engine.Engine
	Log *slog.Logger

	mu      sync.Mutex
	running map[string]context.CancelFunc
	ctx     context.Context
}

func NewSSHPool(e *engine.Engine, log *slog.Logger) *SSHPool {
	return &SSHPool{E: e, Log: log, running: map[string]context.CancelFunc{}}
}

// Start launches workers for all SSH machines and keeps them in sync.
func (p *SSHPool) Start(ctx context.Context) {
	p.mu.Lock()
	p.ctx = ctx
	p.mu.Unlock()
	p.Sync(ctx)
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				p.Sync(ctx)
			}
		}
	}()
}

// Sync starts workers for new SSH machines and stops removed ones.
func (p *SSHPool) Sync(ctx context.Context) {
	ms, err := p.E.Store.ListMachines(ctx)
	if err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx == nil {
		return
	}
	want := map[string]bool{}
	for _, m := range ms {
		if m.Kind != store.MachineSSH {
			continue
		}
		want[m.ID] = true
		if _, ok := p.running[m.ID]; !ok {
			wctx, cancel := context.WithCancel(p.ctx)
			p.running[m.ID] = cancel
			go p.work(wctx, m.ID)
		}
	}
	for id, cancel := range p.running {
		if !want[id] {
			cancel()
			delete(p.running, id)
		}
	}
}

func (p *SSHPool) work(ctx context.Context, machineID string) {
	log := p.Log.With("machine", machineID)
	lastProbe := time.Time{}
	for ctx.Err() == nil {
		m, err := p.E.Store.GetMachine(ctx, machineID)
		if err != nil {
			return // deleted
		}
		target, err := p.target(m)
		if err != nil {
			log.Error("ssh machine misconfigured", "err", err)
			sleep(ctx, time.Minute)
			continue
		}
		// Health: a quick authenticated handshake every minute while idle.
		if time.Since(lastProbe) > time.Minute {
			lastProbe = time.Now()
			pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			c, err := target.Dial(pctx)
			cancel()
			if err != nil {
				log.Warn("ssh machine unreachable", "err", err)
				sleep(ctx, 30*time.Second)
				continue
			}
			c.Close()
			m.Version = "ssh/" + version.Version
			_ = p.E.Store.TouchMachine(ctx, m)
			p.E.Bus.Publish(events.Event{Type: events.MachineUpdated, MachineID: m.ID})
		}
		a, err := p.E.Lease(ctx, m, 25*time.Second)
		if err != nil {
			log.Error("lease", "err", err)
			sleep(ctx, 5*time.Second)
			continue
		}
		if a == nil {
			continue
		}
		p.run(ctx, m, target, a)
		lastProbe = time.Now() // a job just proved reachability
		_ = p.E.Store.TouchMachine(ctx, m)
	}
}

func (p *SSHPool) target(m *store.Machine) (runner.SSHTarget, error) {
	key, err := p.E.Box.Open(m.SSHKeySealed())
	if err != nil {
		return runner.SSHTarget{}, err
	}
	return runner.SSHTarget{Host: m.SSHHost, Port: m.SSHPort, User: m.SSHUser, PrivateKey: key, HostKey: m.SSHHostKey}, nil
}

func (p *SSHPool) run(ctx context.Context, m *store.Machine, target runner.SSHTarget, a *protocol.Assignment) {
	rep := &localReporter{e: p.E, m: m, jobID: a.JobID, cancel: make(chan struct{})}
	hbCtx, stopHB := context.WithCancel(ctx)
	go rep.heartbeat(hbCtx)
	source := func(ctx context.Context) (io.ReadCloser, error) {
		return p.archive(ctx, a)
	}
	res := runner.Execute(ctx, a, &runner.SSH{Target: target}, source, rep)
	stopHB()
	if err := p.E.Complete(context.WithoutCancel(ctx), a.JobID, m, res); err != nil {
		p.Log.Error("complete job", "job", a.JobID, "err", err)
	}
}

// archive streams the build's source from the local mirror.
func (p *SSHPool) archive(ctx context.Context, a *protocol.Assignment) (io.ReadCloser, error) {
	b, err := p.E.Store.GetBuild(ctx, a.BuildID)
	if err != nil {
		return nil, err
	}
	pl, err := p.E.Store.GetPipeline(ctx, b.PipelineID)
	if err != nil {
		return nil, err
	}
	src, err := p.E.Source(pl)
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(p.E.Repos.Archive(ctx, src, a.SHA, pw))
	}()
	return pr, nil
}

// localReporter reports straight into the engine (no HTTP hop).
type localReporter struct {
	e      *engine.Engine
	m      *store.Machine
	jobID  string
	cancel chan struct{}
	once   sync.Once
}

func (r *localReporter) Log(b []byte) {
	_ = r.e.AppendLog(context.Background(), r.jobID, r.m, b)
}

func (r *localReporter) Step(idx int, status string, code *int) {
	_ = r.e.StepUpdate(context.Background(), r.jobID, r.m, protocol.StepUpdate{Index: idx, Status: status, ExitCode: code})
}

func (r *localReporter) Cancelled() <-chan struct{} { return r.cancel }

func (r *localReporter) heartbeat(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cancel, err := r.e.Heartbeat(ctx, r.jobID, r.m)
			if err == engine.ErrNotAssigned || cancel {
				r.once.Do(func() { close(r.cancel) })
			}
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

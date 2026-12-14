package forge

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
)

// Reporter mirrors build status to commit statuses on GitHub/GitLab.
//
// Bus events are coalesced per build: the worker always reads the build's
// *current* state, so a burst of updates becomes one API call and the final
// state is never lost to a slow request.
type Reporter struct {
	Store  *store.Store
	Box    *secret.Box
	Bus    *events.Bus
	Log    *slog.Logger
	Client *http.Client
	// Resolve maps a repository URL to its forge (Detect by default; tests
	// point it at a fake API).
	Resolve func(repoURL string) (Forge, bool)

	mu      sync.Mutex
	baseURL string
	pending map[string]bool     // build IDs with unreported changes
	sent    map[string]string   // build ID -> last state sent
	results map[string]Delivery // pipeline ID -> last delivery
	wake    chan struct{}
}

// Delivery is the outcome of the last status report for a pipeline, shown in
// the pipeline's settings so a bad token is visible instead of silent.
type Delivery struct {
	At    time.Time `json:"at"`
	Build int       `json:"build"`
	State string    `json:"state"`
	Error string    `json:"error,omitempty"`
}

func NewReporter(st *store.Store, box *secret.Box, bus *events.Bus, baseURL string, log *slog.Logger) *Reporter {
	return &Reporter{
		Store: st, Box: box, Bus: bus, Log: log,
		Client: &http.Client{Timeout: 15 * time.Second}, Resolve: Detect,
		baseURL: strings.TrimRight(baseURL, "/"),
		pending: map[string]bool{}, sent: map[string]string{}, results: map[string]Delivery{},
		wake: make(chan struct{}, 1),
	}
}

// LearnBaseURL sets the URL used for "Details" links when none was
// configured, from the first request that tells us where we're served.
func (r *Reporter) LearnBaseURL(u string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.baseURL == "" {
		r.baseURL = strings.TrimRight(u, "/")
	}
}

// LastDelivery returns the last report outcome for a pipeline.
func (r *Reporter) LastDelivery(pipelineID string) (Delivery, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.results[pipelineID]
	return d, ok
}

// Run consumes build events until ctx is done.
func (r *Reporter) Run(ctx context.Context) {
	ch, unsub := r.Bus.Subscribe()
	defer unsub()
	go r.worker(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-ch:
			if ev.Type != events.BuildUpdated || ev.BuildID == "" {
				continue
			}
			r.mu.Lock()
			r.pending[ev.BuildID] = true
			r.mu.Unlock()
			select {
			case r.wake <- struct{}{}:
			default:
			}
		}
	}
}

func (r *Reporter) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		}
		r.mu.Lock()
		ids := make([]string, 0, len(r.pending))
		for id := range r.pending {
			ids = append(ids, id)
		}
		clear(r.pending)
		r.mu.Unlock()
		for _, id := range ids {
			r.report(ctx, id)
		}
	}
}

// StateFor maps a build status to a forge state.
func StateFor(status string) string {
	switch status {
	case store.BuildRunning:
		return StateRunning
	case store.BuildSuccess:
		return StateSuccess
	case store.BuildFailed:
		return StateFailure
	case store.BuildCancelled:
		return StateError
	}
	return StatePending // queued, blocked
}

// Describe is the one-line description shown next to the status.
func Describe(b *store.Build) string {
	n := fmt.Sprintf("Build #%d", b.Number)
	switch b.Status {
	case store.BuildQueued:
		return n + " is waiting for a machine"
	case store.BuildRunning:
		return n + " is running"
	case store.BuildBlocked:
		return n + " is waiting for approval"
	case store.BuildSuccess:
		if b.StartedAt != nil && b.FinishedAt != nil {
			return n + " passed in " + b.FinishedAt.Sub(*b.StartedAt).Round(time.Second).String()
		}
		return n + " passed"
	case store.BuildFailed:
		if b.Error != "" {
			return n + " failed: " + firstLine(b.Error)
		}
		return n + " failed"
	case store.BuildCancelled:
		return n + " was cancelled"
	}
	return n
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

func (r *Reporter) report(ctx context.Context, buildID string) {
	b, err := r.Store.GetBuild(ctx, buildID)
	if err != nil {
		return
	}
	p, err := r.Store.GetPipeline(ctx, b.PipelineID)
	if err != nil || !p.ReportStatus || !p.HasToken || b.SHA == "" {
		return
	}
	f, ok := r.Resolve(p.RepoURL)
	if !ok {
		return
	}
	state := StateFor(b.Status)
	r.mu.Lock()
	same := r.sent[buildID] == state
	base := r.baseURL
	r.mu.Unlock()
	if same {
		return
	}
	token, err := r.Box.Open(p.RepoTokenSealed())
	if err != nil || token == "" {
		return
	}
	st := Status{State: state, Context: "remora/" + p.Slug, Description: Describe(b)}
	if base != "" {
		st.TargetURL = base + "/builds/" + b.ID
	}
	err = f.SetStatus(ctx, r.Client, token, b.SHA, st)
	d := Delivery{At: time.Now().UTC(), Build: b.Number, State: state}
	r.mu.Lock()
	if err != nil {
		d.Error = err.Error()
	} else if store.BuildTerminal(b.Status) {
		delete(r.sent, buildID) // final: nothing more to dedupe, keep the map small
	} else {
		r.sent[buildID] = state
	}
	r.results[p.ID] = d
	r.mu.Unlock()
	if err != nil {
		r.Log.Warn("commit status", "pipeline", p.Slug, "build", b.Number, "err", err)
	}
}

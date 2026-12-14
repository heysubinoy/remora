package forge

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
)

func TestReporterPostsBuildLifecycle(t *testing.T) {
	var mu sync.Mutex
	var states []string
	var target string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		states = append(states, b["state"])
		target = b["target_url"]
		mu.Unlock()
		w.WriteHeader(201)
	}))
	defer api.Close()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secret.LoadBox("", filepath.Join(dir, "key"))
	bus := events.NewBus()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sealed, _ := box.Seal("ghp_test")
	p := &store.Pipeline{Slug: "shop", Name: "Shop", RepoURL: "https://github.com/acme/shop", Branch: "main", Path: "remora.yml", ReportStatus: true}
	if err := st.CreatePipeline(ctx, p, sealed); err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	rep := NewReporter(st, box, bus, "https://ci.example.com/", quiet)
	rep.Resolve = func(u string) (Forge, bool) {
		f, ok := Detect(u)
		f.API = api.URL
		return f, ok
	}
	go rep.Run(ctx)
	time.Sleep(20 * time.Millisecond) // let Run subscribe

	b := &store.Build{PipelineID: p.ID, Trigger: "push", Branch: "main", SHA: "abc123", Status: store.BuildQueued}
	if err := st.CreateBuild(ctx, b); err != nil {
		t.Fatal(err)
	}
	waitFor := func(n int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			l := len(states)
			mu.Unlock()
			if l >= n {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("waited for %d statuses, got %v", n, states)
	}
	publish := func(status string) {
		b.Status = status
		now := time.Now().UTC()
		if status == store.BuildRunning {
			b.StartedAt = &now
		}
		if store.BuildTerminal(status) {
			b.FinishedAt = &now
		}
		st.UpdateBuildStatus(ctx, b)
		bus.Publish(events.Event{Type: events.BuildUpdated, PipelineID: p.ID, BuildID: b.ID, Status: status})
	}

	publish(store.BuildQueued)
	waitFor(1)
	publish(store.BuildBlocked) // also "pending" on GitHub: deduped, no call
	publish(store.BuildRunning)
	waitFor(2)
	publish(store.BuildSuccess)
	waitFor(3)

	mu.Lock()
	defer mu.Unlock()
	want := []string{"pending", "pending", "success"} // running maps to pending on GitHub
	if len(states) != 3 || states[0] != want[0] || states[2] != want[2] {
		t.Fatalf("states = %v, want %v", states, want)
	}
	if target != "https://ci.example.com/builds/"+b.ID {
		t.Fatalf("target_url = %q", target)
	}
	if d, ok := rep.LastDelivery(p.ID); !ok || d.Error != "" || d.State != StateSuccess {
		t.Fatalf("last delivery = %+v %v", d, ok)
	}
}

func TestReporterSkipsWhenOff(t *testing.T) {
	called := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer api.Close()
	dir := t.TempDir()
	st, _ := store.Open(filepath.Join(dir, "db"))
	defer st.Close()
	box, _ := secret.LoadBox("", filepath.Join(dir, "key"))
	ctx := context.Background()
	sealed, _ := box.Seal("ghp_test")
	off := &store.Pipeline{Slug: "off", Name: "Off", RepoURL: "https://github.com/a/off", Branch: "main", Path: "remora.yml", ReportStatus: false}
	notoken := &store.Pipeline{Slug: "nt", Name: "NT", RepoURL: "https://github.com/a/nt", Branch: "main", Path: "remora.yml", ReportStatus: true}
	st.CreatePipeline(ctx, off, sealed)
	st.CreatePipeline(ctx, notoken, nil)
	rep := NewReporter(st, box, events.NewBus(), "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	rep.Resolve = func(u string) (Forge, bool) { f, ok := Detect(u); f.API = api.URL; return f, ok }
	for _, p := range []*store.Pipeline{off, notoken} {
		b := &store.Build{PipelineID: p.ID, Trigger: "manual", Branch: "main", SHA: "abc", Status: store.BuildRunning}
		st.CreateBuild(ctx, b)
		rep.report(ctx, b.ID)
	}
	if called {
		t.Fatal("reported a status for a pipeline with reporting off or no token")
	}
}

// Package agent is the process that runs on a machine and executes jobs.
// It only makes outbound HTTPS calls to the server.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/heysubinoy/remora/internal/protocol"
	"github.com/heysubinoy/remora/internal/runner"
	"github.com/heysubinoy/remora/internal/version"
)

// Config is persisted after registration so restarts don't need the join token.
type Config struct {
	Server     string `json:"server"`
	MachineID  string `json:"machineId"`
	Name       string `json:"name"`
	AgentToken string `json:"agentToken"`
}

type Agent struct {
	cfg     Config
	workDir string
	http    *http.Client
	log     *slog.Logger
	slots   int
}

// Options for starting an agent.
type Options struct {
	Server     string
	JoinToken  string
	Name       string
	Labels     []string
	ConfigPath string
	WorkDir    string
	Slots      int
	Log        *slog.Logger
}

// Start registers if needed and returns a ready agent.
func Start(ctx context.Context, o Options) (*Agent, error) {
	a := &Agent{workDir: o.WorkDir, log: o.Log, slots: max(o.Slots, 1), http: &http.Client{Timeout: 0}}
	if err := os.MkdirAll(o.WorkDir, 0o755); err != nil {
		return nil, err
	}
	cfg, err := loadConfig(o.ConfigPath)
	switch {
	case err == nil && (o.Server == "" || strings.TrimRight(o.Server, "/") == cfg.Server):
		a.cfg = *cfg
		a.log.Info("using saved registration", "machine", cfg.Name, "config", o.ConfigPath)
	case o.JoinToken != "":
		if o.Server == "" {
			return nil, errors.New("--server is required to register")
		}
		a.cfg.Server = strings.TrimRight(o.Server, "/")
		if err := a.register(ctx, o); err != nil {
			return nil, err
		}
		if err := saveConfig(o.ConfigPath, a.cfg); err != nil {
			return nil, fmt.Errorf("save agent config: %w", err)
		}
		a.log.Info("registered", "machine", a.cfg.Name, "config", o.ConfigPath)
	default:
		return nil, fmt.Errorf("this machine is not registered yet — run with --server and --join (copy the command from Machines → Add machine in the Remora UI)")
	}
	return a, nil
}

func loadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if c.AgentToken == "" || c.Server == "" {
		return nil, errors.New("incomplete config")
	}
	return &c, nil
}

func saveConfig(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(path, b, 0o600)
}

func (a *Agent) register(ctx context.Context, o Options) error {
	name := o.Name
	if name == "" {
		name, _ = os.Hostname()
	}
	var resp protocol.RegisterResponse
	err := a.call(ctx, http.MethodPost, "/agent/v1/register", "", protocol.RegisterRequest{JoinToken: o.JoinToken, Name: name, Labels: o.Labels, Facts: Facts(), Slots: o.Slots}, &resp)
	if err != nil {
		return fmt.Errorf("register: %w", err)
	}
	a.cfg.MachineID, a.cfg.Name, a.cfg.AgentToken = resp.MachineID, resp.Name, resp.AgentToken
	return nil
}

// Facts describes this machine.
func Facts() protocol.Facts {
	host, _ := os.Hostname()
	labels := []string{runtime.GOOS, runtime.GOARCH}
	if dockerAvailable() {
		labels = append(labels, "docker")
	}
	return protocol.Facts{OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: host, Version: version.Version, AutoLabels: labels}
}

var (
	dockerOnce sync.Once
	dockerOK   bool
)

func dockerAvailable() bool {
	dockerOnce.Do(func() {
		if _, err := exec.LookPath("docker"); err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		dockerOK = exec.CommandContext(ctx, "docker", "info").Run() == nil
	})
	return dockerOK
}

// Run leases and executes jobs until ctx is cancelled. Running jobs are
// allowed to finish on shutdown (up to the job's own timeout).
func (a *Agent) Run(ctx context.Context) error {
	a.log.Info("agent online", "server", a.cfg.Server, "machine", a.cfg.Name, "slots", a.slots)
	var wg sync.WaitGroup
	for i := 0; i < a.slots; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.loop(ctx)
		}()
	}
	wg.Wait()
	return nil
}

func (a *Agent) loop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		var asg protocol.Assignment
		err := a.call(ctx, http.MethodPost, "/agent/v1/lease", a.cfg.AgentToken, protocol.LeaseRequest{Facts: Facts(), WaitSeconds: 25}, &asg)
		if errors.Is(err, errNoContent) {
			backoff = time.Second
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var he *httpError
			if errors.As(err, &he) && he.status == http.StatusUnauthorized {
				a.log.Error("server rejected this agent's token — the machine was probably removed; re-register with a new join command")
				backoff = time.Minute
			} else {
				a.log.Warn("lease failed, retrying", "err", err, "in", backoff)
			}
			sleep(ctx, backoff)
			backoff = min(backoff*2, time.Minute)
			continue
		}
		backoff = time.Second
		a.execute(context.WithoutCancel(ctx), &asg)
	}
}

func (a *Agent) execute(ctx context.Context, asg *protocol.Assignment) {
	log := a.log.With("pipeline", asg.Pipeline, "build", asg.BuildNumber, "job", asg.JobKey)
	log.Info("job started")
	started := time.Now()
	rep := &httpReporter{a: a, jobID: asg.JobID, cancel: make(chan struct{})}
	hbCtx, stopHB := context.WithCancel(ctx)
	rep.wg.Add(1)
	go rep.heartbeat(hbCtx)

	source := func(ctx context.Context) (io.ReadCloser, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.Server+"/agent/v1/jobs/"+asg.JobID+"/source", nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+a.cfg.AgentToken)
		resp, err := a.http.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			defer resp.Body.Close()
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			return nil, fmt.Errorf("server returned %s: %s", resp.Status, strings.TrimSpace(string(b)))
		}
		return resp.Body, nil
	}
	res := runner.Execute(ctx, asg, &runner.Local{WorkDir: a.workDir}, source, rep)
	stopHB()
	rep.wait()

	for attempt := 0; attempt < 10; attempt++ {
		err := a.call(ctx, http.MethodPost, "/agent/v1/jobs/"+asg.JobID+"/complete", a.cfg.AgentToken, res, nil)
		if err == nil {
			break
		}
		var he *httpError
		if errors.As(err, &he) && he.status < 500 {
			log.Warn("server refused job result", "err", err)
			break
		}
		sleep(ctx, time.Duration(attempt+1)*time.Second)
	}
	log.Info("job finished", "status", res.Status, "took", time.Since(started).Round(time.Millisecond))
}

type httpReporter struct {
	a      *Agent
	jobID  string
	cancel chan struct{}
	once   sync.Once
	wg     sync.WaitGroup
	logMu  sync.Mutex // keep log chunks in order
}

func (r *httpReporter) Log(b []byte) {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	for attempt := 0; attempt < 3; attempt++ {
		if err := r.a.post(context.Background(), "/agent/v1/jobs/"+r.jobID+"/logs", b); err == nil {
			return
		}
		time.Sleep(time.Duration(attempt+1) * 500 * time.Millisecond)
	}
}

func (r *httpReporter) Step(idx int, status string, code *int) {
	_ = r.a.call(context.Background(), http.MethodPost, "/agent/v1/jobs/"+r.jobID+"/step", r.a.cfg.AgentToken, protocol.StepUpdate{Index: idx, Status: status, ExitCode: code}, nil)
}

func (r *httpReporter) Cancelled() <-chan struct{} { return r.cancel }

func (r *httpReporter) wait() { r.wg.Wait() }

func (r *httpReporter) heartbeat(ctx context.Context) {
	defer r.wg.Done()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			var hb protocol.HeartbeatResponse
			err := r.a.call(ctx, http.MethodPost, "/agent/v1/jobs/"+r.jobID+"/heartbeat", r.a.cfg.AgentToken, struct{}{}, &hb)
			var he *httpError
			if (err == nil && hb.Cancel) || (errors.As(err, &he) && he.status == http.StatusConflict) {
				r.once.Do(func() { close(r.cancel) })
			}
		}
	}
}

var errNoContent = errors.New("no content")

type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return fmt.Sprintf("%d: %s", e.status, e.msg) }

func (a *Agent) call(ctx context.Context, method, path, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, a.cfg.Server+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "remora-agent/"+version.Version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		if out != nil {
			return errNoContent // caller expected a body (e.g. lease: no work)
		}
		return nil
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = json.Unmarshal(b, &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(string(b))
		}
		return &httpError{status: resp.StatusCode, msg: e.Error}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (a *Agent) post(ctx context.Context, path string, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.Server+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.cfg.AgentToken)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("log upload: %s", resp.Status)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

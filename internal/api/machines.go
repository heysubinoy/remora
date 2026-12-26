package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/runner"
	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
)

// Online thresholds: agents long-poll every ≤25s; SSH machines are probed
// every minute by the connector.
const (
	agentOnlineWindow = 45 * time.Second
	sshOnlineWindow   = 150 * time.Second
)

func online(m *store.Machine) bool {
	if m.LastSeenAt == nil {
		return false
	}
	window := agentOnlineWindow
	if m.Kind == store.MachineSSH {
		window = sshOnlineWindow
	}
	return time.Since(*m.LastSeenAt) < window
}

type waitingJob struct {
	JobID    string     `json:"jobId"`
	JobName  string     `json:"jobName"`
	BuildID  string     `json:"buildId"`
	RunsOn   []string   `json:"runsOn"`
	Since    *time.Time `json:"since"`
	Eligible int        `json:"eligibleMachines"` // online, unpaused machines with matching labels
}

func (s *Server) listMachines(w http.ResponseWriter, r *http.Request) {
	ms, err := s.St.ListMachines(r.Context())
	if err != nil {
		s.writeStoreErr(w, err, "machines")
		return
	}
	running, err := s.St.RunningJobsByMachine(r.Context())
	if err != nil {
		s.writeStoreErr(w, err, "machines")
		return
	}
	for _, m := range ms {
		m.Online = online(m)
		if rj := running[m.ID]; rj != nil {
			m.RunningJobs = rj
		}
	}
	queued, err := s.St.QueuedJobs(r.Context())
	if err != nil {
		s.writeStoreErr(w, err, "jobs")
		return
	}
	waiting := []waitingJob{}
	for _, j := range queued {
		wj := waitingJob{JobID: j.ID, JobName: j.Name, BuildID: j.BuildID, RunsOn: j.RunsOn, Since: j.QueuedAt}
		for _, m := range ms {
			have := map[string]bool{}
			for _, l := range m.AllLabels() {
				have[l] = true
			}
			if m.Online && !m.Paused && store.LabelsMatch(j.RunsOn, have) {
				wj.Eligible++
			}
		}
		waiting = append(waiting, wj)
	}
	if ms == nil {
		ms = []*store.Machine{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"machines": ms, "queue": waiting})
}

type machinePatch struct {
	Name        *string   `json:"name"`
	Labels      *[]string `json:"labels"`
	Paused      *bool     `json:"paused"`
	Concurrency *int      `json:"concurrency"`
}

func (s *Server) updateMachine(w http.ResponseWriter, r *http.Request) {
	m, err := s.St.GetMachine(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "machine")
		return
	}
	var req machinePatch
	if !decode(w, r, &req) {
		return
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if !slugRe.MatchString(n) {
			writeFieldErrs(w, map[string]string{"name": "Use lowercase letters, digits and dashes"})
			return
		}
		m.Name = n
	}
	if req.Labels != nil {
		m.Labels = engine.SplitLabels(strings.Join(*req.Labels, ","))
	}
	if req.Paused != nil {
		m.Paused = *req.Paused
	}
	if req.Concurrency != nil {
		if *req.Concurrency < 1 || *req.Concurrency > 64 {
			writeFieldErrs(w, map[string]string{"concurrency": "Between 1 and 64"})
			return
		}
		m.Concurrency = *req.Concurrency
	}
	if err := s.St.UpdateMachineSettings(r.Context(), m); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeFieldErrs(w, map[string]string{"name": "Another machine already has this name"})
			return
		}
		s.writeStoreErr(w, err, "machine")
		return
	}
	s.E.WakeMachines()
	s.E.Bus.Publish(events.Event{Type: events.MachineUpdated, MachineID: m.ID})
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) deleteMachine(w http.ResponseWriter, r *http.Request) {
	m, err := s.St.GetMachine(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "machine")
		return
	}
	if err := s.St.DeleteMachine(r.Context(), m.ID); err != nil {
		s.writeStoreErr(w, err, "machine")
		return
	}
	// Running jobs on it will be reaped when heartbeats stop being accepted.
	if s.SSH != nil {
		s.SSH.Sync(r.Context())
	}
	s.E.Bus.Publish(events.Event{Type: events.MachineUpdated, MachineID: m.ID})
	w.WriteHeader(http.StatusNoContent)
}

// ---------- join tokens (one-line agent install) ----------

type joinReq struct {
	Labels   []string `json:"labels"`
	TTLHours int      `json:"ttlHours"`
}

func (s *Server) createJoinToken(w http.ResponseWriter, r *http.Request) {
	var req joinReq
	if r.ContentLength > 0 && !decode(w, r, &req) {
		return
	}
	if req.TTLHours <= 0 {
		req.TTLHours = 24
	}
	if req.TTLHours > 24*30 {
		req.TTLHours = 24 * 30
	}
	labels := engine.SplitLabels(strings.Join(req.Labels, ","))
	tok, jt, err := s.St.CreateJoinToken(r.Context(), labels, time.Duration(req.TTLHours)*time.Hour)
	if err != nil {
		s.writeStoreErr(w, err, "join token")
		return
	}
	base := s.publicURL(r)
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":     tok,
		"joinToken": jt,
		"commands": map[string]string{
			"unix":    "curl -fsSL " + base + "/install.sh | sh -s -- --join " + tok,
			"windows": "& ([scriptblock]::Create((irm " + base + "/install.ps1))) -Join " + tok,
			"docker":  "docker run -d --name remora-agent --restart unless-stopped -v /var/run/docker.sock:/var/run/docker.sock -v remora-agent:/var/lib/remora ghcr.io/heysubinoy/remora agent --server " + base + " --join " + tok,
		},
	})
}

func (s *Server) listJoinTokens(w http.ResponseWriter, r *http.Request) {
	ts, err := s.St.ListJoinTokens(r.Context())
	if err != nil {
		s.writeStoreErr(w, err, "join tokens")
		return
	}
	if ts == nil {
		ts = []*store.JoinToken{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"joinTokens": ts})
}

func (s *Server) deleteJoinToken(w http.ResponseWriter, r *http.Request) {
	if err := s.St.DeleteJoinToken(r.Context(), r.PathValue("id")); err != nil {
		s.writeStoreErr(w, err, "join token")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- SSH machines (agentless) ----------

type sshReq struct {
	Name        string   `json:"name"`
	Host        string   `json:"host"`
	Port        int      `json:"port"`
	User        string   `json:"user"`
	PrivateKey  string   `json:"privateKey"`
	Fingerprint string   `json:"fingerprint"` // the one the user confirmed
	Labels      []string `json:"labels"`
}

func (req *sshReq) target() runner.SSHTarget {
	if req.Port == 0 {
		req.Port = 22
	}
	return runner.SSHTarget{Host: strings.TrimSpace(req.Host), Port: req.Port, User: strings.TrimSpace(req.User), PrivateKey: req.PrivateKey, HostKey: req.Fingerprint}
}

func (req *sshReq) basicErrs() map[string]string {
	errs := map[string]string{}
	if strings.TrimSpace(req.Host) == "" {
		errs["host"] = "Enter a hostname or IP"
	}
	if strings.TrimSpace(req.User) == "" {
		errs["user"] = "Enter the SSH user"
	}
	if !strings.Contains(req.PrivateKey, "PRIVATE KEY") {
		errs["privateKey"] = "Paste a PEM/OpenSSH private key"
	}
	if req.Port < 0 || req.Port > 65535 {
		errs["port"] = "Invalid port"
	}
	return errs
}

func (s *Server) probeSSH(w http.ResponseWriter, r *http.Request) {
	var req sshReq
	if !decode(w, r, &req) {
		return
	}
	if errs := req.basicErrs(); len(errs) > 0 {
		writeFieldErrs(w, errs)
		return
	}
	t := req.target()
	t.HostKey = "" // probing: record whatever key is presented
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := t.Probe(ctx)
	if err != nil {
		writeErr(w, statusUpstreamFailed, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) createSSHMachine(w http.ResponseWriter, r *http.Request) {
	var req sshReq
	if !decode(w, r, &req) {
		return
	}
	errs := req.basicErrs()
	req.Name = strings.TrimSpace(req.Name)
	if !slugRe.MatchString(req.Name) {
		errs["name"] = "Use lowercase letters, digits and dashes"
	}
	if !strings.HasPrefix(req.Fingerprint, "SHA256:") {
		errs["fingerprint"] = "Test the connection and confirm the host key first"
	}
	if len(errs) > 0 {
		writeFieldErrs(w, errs)
		return
	}
	// Connect again with the confirmed key pinned: proves it's the same host.
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	t := req.target()
	res, err := t.Probe(ctx)
	if err != nil {
		writeErr(w, statusUpstreamFailed, err.Error())
		return
	}
	sealed, err := s.E.Box.Seal(req.PrivateKey)
	if err != nil {
		s.writeStoreErr(w, err, "machine")
		return
	}
	m := &store.Machine{
		Name: req.Name, Kind: store.MachineSSH, Labels: engine.SplitLabels(strings.Join(req.Labels, ",")),
		AutoLabels: res.AutoLabels, OS: res.OS, Arch: res.Arch, Hostname: res.Hostname,
		SSHHost: t.Host, SSHPort: t.Port, SSHUser: t.User, SSHHostKey: req.Fingerprint, Concurrency: 1,
	}
	if err := s.St.CreateMachine(r.Context(), m, "", sealed); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeFieldErrs(w, map[string]string{"name": "Another machine already has this name"})
			return
		}
		s.writeStoreErr(w, err, "machine")
		return
	}
	_ = s.St.TouchMachine(r.Context(), m)
	if s.SSH != nil {
		s.SSH.Sync(context.WithoutCancel(r.Context()))
	}
	s.E.Bus.Publish(events.Event{Type: events.MachineUpdated, MachineID: m.ID})
	writeJSON(w, http.StatusCreated, m)
}

// ---------- API tokens ----------

type tokenReq struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	ts, err := s.St.ListAPITokens(r.Context())
	if err != nil {
		s.writeStoreErr(w, err, "tokens")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": ts})
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var req tokenReq
	if !decode(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	errs := map[string]string{}
	if req.Name == "" || len(req.Name) > 60 {
		errs["name"] = "Name it after who will use it, e.g. claude-code or deploy-bot"
	}
	if req.Scope != store.ScopeRead && req.Scope != store.ScopeWrite && req.Scope != store.ScopeAdmin {
		errs["scope"] = "Choose read, write or admin"
	}
	if len(errs) > 0 {
		writeFieldErrs(w, errs)
		return
	}
	tok, t, err := s.St.CreateAPIToken(r.Context(), req.Name, req.Scope)
	if err != nil {
		s.writeStoreErr(w, err, "token")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": tok, "info": t})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if p := PrincipalFrom(r.Context()); p != nil && p.TokenID == id {
		writeErr(w, http.StatusConflict, "You can't revoke the token you're signed in with")
		return
	}
	ts, err := s.St.ListAPITokens(r.Context())
	if err == nil {
		admins, target := 0, ""
		for _, t := range ts {
			if t.Scope == store.ScopeAdmin {
				admins++
			}
			if t.ID == id {
				target = t.Scope
			}
		}
		if target == store.ScopeAdmin && admins <= 1 {
			writeErr(w, http.StatusConflict, "This is the last admin token — create another before revoking it")
			return
		}
	}
	if err := s.St.DeleteAPIToken(r.Context(), id); err != nil {
		s.writeStoreErr(w, err, "token")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- agent protocol ----------

func (s *Server) agentRegister(w http.ResponseWriter, r *http.Request) {
	if !s.allowLogin(clientIP(r)) {
		writeErr(w, http.StatusTooManyRequests, "too many attempts")
		return
	}
	var req struct {
		JoinToken string   `json:"joinToken"`
		Name      string   `json:"name"`
		Labels    []string `json:"labels"`
		Slots     int      `json:"slots"`
		Facts     struct {
			OS         string   `json:"os"`
			Arch       string   `json:"arch"`
			Hostname   string   `json:"hostname"`
			Version    string   `json:"version"`
			AutoLabels []string `json:"autoLabels"`
		} `json:"facts"`
	}
	if !decode(w, r, &req) {
		return
	}
	jt, err := s.St.LookupJoinToken(r.Context(), req.JoinToken)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "join token is invalid or expired — create a new one in Machines → Add machine")
		return
	}
	base := slugify(req.Name)
	if base == "" {
		base = "machine"
	}
	labels := engine.SplitLabels(strings.Join(append(jt.Labels, req.Labels...), ","))
	agentTok := secret.NewToken(secret.PrefixAgent)
	m := &store.Machine{
		Kind: store.MachineAgent, Labels: labels, AutoLabels: engine.SplitLabels(strings.Join(req.Facts.AutoLabels, ",")),
		OS: req.Facts.OS, Arch: req.Facts.Arch, Hostname: req.Facts.Hostname, Version: req.Facts.Version, Concurrency: min(max(req.Slots, 1), 64),
	}
	// Pick a free name: web-1, web-2, ...
	for i := 0; i < 50; i++ {
		m.Name = base
		if i > 0 {
			m.Name = base + "-" + strconv.Itoa(i+1)
		}
		err = s.St.CreateMachine(r.Context(), m, secret.Hash(agentTok), nil)
		if !errors.Is(err, store.ErrConflict) {
			break
		}
	}
	if err != nil {
		s.writeStoreErr(w, err, "machine")
		return
	}
	_ = s.St.TouchMachine(r.Context(), m)
	s.Log.Info("machine joined", "name", m.Name, "os", m.OS, "arch", m.Arch, "labels", labels)
	s.E.Bus.Publish(events.Event{Type: events.MachineUpdated, MachineID: m.ID})
	writeJSON(w, http.StatusCreated, map[string]string{"machineId": m.ID, "name": m.Name, "agentToken": agentTok})
}

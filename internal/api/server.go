// Package api serves Remora's HTTP surface: the JSON API used by the web UI
// and CLI, the agent protocol, live event streams, the MCP endpoint, the
// install scripts, and the embedded UI itself.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/heysubinoy/remora/internal/connector"
	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/forge"
	"github.com/heysubinoy/remora/internal/store"
)

// Config for the HTTP layer.
type Config struct {
	PublicURL     string // e.g. https://ci.example.com; derived from requests if empty
	SecureCookies bool
	DownloadsDir  string // agent binaries for other platforms (remora-linux-arm64, ...)
}

type Server struct {
	E     *engine.Engine
	St    *store.Store
	SSH   *connector.SSHPool
	Cfg   Config
	Log   *slog.Logger
	UI    fs.FS           // embedded web/dist; nil = API only
	MCP   http.Handler    // set by the mcp package
	Forge *forge.Reporter // commit statuses; nil = off
	mux   *http.ServeMux

	loginMu    sync.Mutex
	loginTries map[string][]time.Time

	hooksMu sync.Mutex
	hooks   map[string]Received // pipeline ID -> last webhook delivery
}

func New(e *engine.Engine, ssh *connector.SSHPool, cfg Config, ui fs.FS, log *slog.Logger) *Server {
	s := &Server{E: e, St: e.Store, SSH: ssh, Cfg: cfg, UI: ui, Log: log, mux: http.NewServeMux(), loginTries: map[string][]time.Time{}, hooks: map[string]Received{}}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.recoverer(s.logRequests(s.securityHeaders(s.mux)))
}

func (s *Server) routes() {
	m := s.mux
	read, write, admin := store.ScopeRead, store.ScopeWrite, store.ScopeAdmin

	// Health & meta (unauthenticated).
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	m.HandleFunc("GET /readyz", s.readyz)
	m.HandleFunc("GET /metrics", s.metrics)
	m.HandleFunc("GET /install.sh", s.installSh)
	m.HandleFunc("GET /install.ps1", s.installPs1)
	m.HandleFunc("GET /download/{file}", s.download)
	m.HandleFunc("GET /api/v1/schema/pipeline.json", s.pipelineSchema)

	// Session.
	m.HandleFunc("POST /api/v1/session", s.login)
	m.HandleFunc("DELETE /api/v1/session", s.logout)
	m.Handle("GET /api/v1/me", s.auth(read, s.me))

	// Pipelines.
	m.Handle("GET /api/v1/pipelines", s.auth(read, s.listPipelines))
	m.Handle("POST /api/v1/pipelines", s.auth(admin, s.createPipeline))
	m.Handle("GET /api/v1/pipelines/{id}", s.auth(read, s.getPipeline))
	m.Handle("PATCH /api/v1/pipelines/{id}", s.auth(admin, s.updatePipeline))
	m.Handle("DELETE /api/v1/pipelines/{id}", s.auth(admin, s.deletePipeline))
	m.Handle("GET /api/v1/pipelines/{id}/file", s.auth(read, s.getPipelineFile))
	m.Handle("PUT /api/v1/pipelines/{id}/file", s.auth(write, s.putPipelineFile))
	m.Handle("POST /api/v1/pipelines/{id}/builds", s.auth(write, s.triggerBuild))
	m.Handle("GET /api/v1/pipelines/{id}/secrets", s.auth(read, s.listSecrets))
	m.Handle("PUT /api/v1/pipelines/{id}/secrets/{name}", s.auth(admin, s.putSecret))
	m.Handle("DELETE /api/v1/pipelines/{id}/secrets/{name}", s.auth(admin, s.deleteSecret))
	m.Handle("GET /api/v1/pipelines/{id}/webhook", s.auth(admin, s.getWebhook))
	m.Handle("POST /api/v1/pipelines/{id}/webhook", s.auth(admin, s.rotateWebhook))
	m.Handle("DELETE /api/v1/pipelines/{id}/webhook", s.auth(admin, s.disableWebhook))
	m.HandleFunc("POST /hooks/{id}", s.webhook) // authenticated by the webhook secret
	m.Handle("POST /api/v1/validate", s.auth(read, s.validate))

	// Builds & jobs.
	m.Handle("GET /api/v1/builds", s.auth(read, s.listBuilds))
	m.Handle("GET /api/v1/builds/{id}", s.auth(read, s.getBuild))
	m.Handle("POST /api/v1/builds/{id}/cancel", s.auth(write, s.cancelBuild))
	m.Handle("POST /api/v1/builds/{id}/retry", s.auth(write, s.retryBuild))
	m.Handle("POST /api/v1/jobs/{id}/approve", s.auth(write, s.approveJob))
	m.Handle("GET /api/v1/jobs/{id}/log", s.auth(read, s.getJobLog))
	m.Handle("GET /api/v1/jobs/{id}/log/stream", s.auth(read, s.streamJobLog))
	m.Handle("GET /api/v1/events", s.auth(read, s.streamEvents))

	// Machines.
	m.Handle("GET /api/v1/machines", s.auth(read, s.listMachines))
	m.Handle("PATCH /api/v1/machines/{id}", s.auth(admin, s.updateMachine))
	m.Handle("DELETE /api/v1/machines/{id}", s.auth(admin, s.deleteMachine))
	m.Handle("GET /api/v1/join-tokens", s.auth(admin, s.listJoinTokens))
	m.Handle("POST /api/v1/join-tokens", s.auth(admin, s.createJoinToken))
	m.Handle("DELETE /api/v1/join-tokens/{id}", s.auth(admin, s.deleteJoinToken))
	m.Handle("POST /api/v1/machines/ssh/probe", s.auth(admin, s.probeSSH))
	m.Handle("POST /api/v1/machines/ssh", s.auth(admin, s.createSSHMachine))

	// Tokens.
	m.Handle("GET /api/v1/tokens", s.auth(admin, s.listTokens))
	m.Handle("POST /api/v1/tokens", s.auth(admin, s.createToken))
	m.Handle("DELETE /api/v1/tokens/{id}", s.auth(admin, s.deleteToken))

	// Agent protocol.
	m.HandleFunc("POST /agent/v1/register", s.agentRegister)
	m.Handle("POST /agent/v1/lease", s.agentAuth(s.agentLease))
	m.Handle("GET /agent/v1/jobs/{id}/source", s.agentAuth(s.agentSource))
	m.Handle("POST /agent/v1/jobs/{id}/logs", s.agentAuth(s.agentLogs))
	m.Handle("POST /agent/v1/jobs/{id}/step", s.agentAuth(s.agentStep))
	m.Handle("POST /agent/v1/jobs/{id}/heartbeat", s.agentAuth(s.agentHeartbeat))
	m.Handle("POST /agent/v1/jobs/{id}/complete", s.agentAuth(s.agentComplete))

	// MCP (streamable HTTP). The handler verifies the bearer token itself and
	// each tool checks the token's scope.
	m.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if s.MCP == nil {
			writeErr(w, http.StatusNotFound, "MCP is disabled")
			return
		}
		s.MCP.ServeHTTP(w, r)
	})

	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { writeErr(w, http.StatusNotFound, "no such endpoint") })
	m.HandleFunc("/", s.serveUI)
}

// ---------- middleware ----------

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)
		// Long-polls and streams are noise at info level.
		if strings.HasPrefix(r.URL.Path, "/agent/v1/") || strings.HasSuffix(r.URL.Path, "/stream") || r.URL.Path == "/api/v1/events" || r.URL.Path == "/healthz" || !strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/mcp" {
			if sw.status < 400 {
				return
			}
		}
		s.Log.Info("http", "method", r.Method, "path", r.URL.Path, "status", sw.status, "took", time.Since(start).Round(time.Microsecond))
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.Log.Error("panic", "err", v, "path", r.URL.Path, "stack", string(debug.Stack()))
				writeErr(w, http.StatusInternalServerError, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		if !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/agent/") {
			h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; font-src 'self'; frame-ancestors 'none'")
		}
		next.ServeHTTP(w, r)
	})
}

// ---------- helpers ----------

type apiError struct {
	Error    string `json:"error"`
	Problems any    `json:"problems,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, apiError{Error: msg})
}

// writeStoreErr maps common errors to status codes.
func (s *Server) writeStoreErr(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, what+" not found")
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, what+" already exists")
	case errors.Is(err, context.Canceled):
	default:
		s.Log.Error("request failed", "what", what, "err", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") {
		writeErr(w, http.StatusUnsupportedMediaType, "send JSON (Content-Type: application/json)")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// publicURL is where machines and browsers reach this server.
func (s *Server) publicURL(r *http.Request) string {
	if s.Cfg.PublicURL != "" {
		return strings.TrimRight(s.Cfg.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// statusUpstreamFailed answers "a system Remora depends on (a Git host, an SSH
// server) failed". It is 424 rather than 502 on purpose: reverse proxies such
// as Cloudflare and nginx replace 502/503/504 bodies with their own error
// pages, which would hide the explanation people need to fix the problem.
const statusUpstreamFailed = http.StatusFailedDependency

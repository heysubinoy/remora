// Command remora is a self-hosted build server: one binary that is the
// server, the agent, and the CLI.
//
//	remora server            run the server (UI, API, MCP, scheduler)
//	remora server --demo     ...with a sample pipeline and a built-in machine
//	remora agent             run jobs on this machine
//	remora validate FILE     check a remora.yml
//	remora token create      mint an API token directly in the database
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/heysubinoy/remora/internal/agent"
	"github.com/heysubinoy/remora/internal/api"
	"github.com/heysubinoy/remora/internal/connector"
	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/forge"
	"github.com/heysubinoy/remora/internal/logs"
	"github.com/heysubinoy/remora/internal/mcp"
	"github.com/heysubinoy/remora/internal/pipeline"
	"github.com/heysubinoy/remora/internal/repo"
	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
	"github.com/heysubinoy/remora/internal/version"
	"github.com/heysubinoy/remora/internal/web"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "server":
		err = runServer(os.Args[2:])
	case "agent":
		err = runAgent(os.Args[2:])
	case "validate":
		err = runValidate(os.Args[2:])
	case "token":
		err = runToken(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println("remora", version.Version, version.Commit)
	case "help", "--help", "-h":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "remora: unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "remora:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `Remora — a self-hosted build server.

Usage:
  remora server [--addr :8080] [--data ./data] [--demo]
  remora agent  [--server URL --join TOKEN] [--name NAME] [--labels a,b]
  remora validate remora.yml
  remora token create --name NAME --scope read|write|admin
  remora version

Run "remora <command> --help" for flags. Every flag can also be set with an
environment variable, e.g. REMORA_ADDR, REMORA_DATA_DIR, REMORA_PUBLIC_URL.
`)
}

// env returns an environment variable or a default.
func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

func newLogger(level, format string) *slog.Logger {
	var lv slog.Level
	_ = lv.UnmarshalText([]byte(level))
	opts := &slog.HandlerOptions{Level: lv}
	if format == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}

// ---------- server ----------

func runServer(args []string) error {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	addr := fs.String("addr", env("REMORA_ADDR", ":8080"), "listen address (REMORA_ADDR)")
	dataDir := fs.String("data", env("REMORA_DATA_DIR", "./data"), "data directory: database, logs, repo mirrors (REMORA_DATA_DIR)")
	publicURL := fs.String("public-url", env("REMORA_PUBLIC_URL", ""), "URL machines and browsers use to reach this server (REMORA_PUBLIC_URL)")
	poll := fs.Duration("poll", envDuration("REMORA_POLL_INTERVAL", 60*time.Second), "how often to check repos for new commits; 0 disables (REMORA_POLL_INTERVAL)")
	logLevel := fs.String("log-level", env("REMORA_LOG_LEVEL", "info"), "debug, info, warn, error (REMORA_LOG_LEVEL)")
	logFormat := fs.String("log-format", env("REMORA_LOG_FORMAT", "text"), "text or json (REMORA_LOG_FORMAT)")
	downloads := fs.String("downloads", env("REMORA_DOWNLOADS_DIR", ""), "directory with agent binaries for other platforms (REMORA_DOWNLOADS_DIR)")
	secureCookies := fs.Bool("secure-cookies", env("REMORA_SECURE_COOKIES", "") == "true", "mark session cookies Secure — set when behind HTTPS (REMORA_SECURE_COOKIES)")
	demo := fs.Bool("demo", env("REMORA_DEMO", "") == "true", "seed a sample pipeline and run a built-in machine")
	noMCP := fs.Bool("no-mcp", env("REMORA_MCP", "on") == "off", "disable the /mcp endpoint")
	_ = fs.Parse(args)

	log := newLogger(*logLevel, *logFormat)
	if err := os.MkdirAll(*dataDir, 0o750); err != nil {
		return err
	}
	box, err := secret.LoadBox(os.Getenv("REMORA_SECRET_KEY"), filepath.Join(*dataDir, "secret.key"))
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(*dataDir, "remora.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	logStore, err := logs.New(filepath.Join(*dataDir, "logs"))
	if err != nil {
		return err
	}
	repos, err := repo.NewManager(filepath.Join(*dataDir, "repos"))
	if err != nil {
		return err
	}
	bus := events.NewBus()
	eng := engine.New(st, logStore, repos, box, bus, log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := bootstrapAdmin(ctx, st, *dataDir); err != nil {
		return err
	}

	sshPool := connector.NewSSHPool(eng, log)
	srv := api.New(eng, sshPool, api.Config{PublicURL: *publicURL, SecureCookies: *secureCookies, DownloadsDir: *downloads}, web.FS(), log)
	if !*noMCP {
		srv.MCP = mcp.Handler(eng)
	}
	reporter := forge.NewReporter(st, box, bus, *publicURL, log)
	srv.Forge = reporter

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No WriteTimeout: log streams and agent long-polls are long-lived;
		// each handler bounds its own work.
	}

	go eng.Run(ctx, *poll)
	go reporter.Run(ctx)
	sshPool.Start(ctx)

	localURL := "http://" + localAddr(ln.Addr())
	if *demo {
		if err := seedDemo(ctx, eng, *dataDir, localURL, log); err != nil {
			log.Error("demo setup failed", "err", err)
		}
	}

	errc := make(chan error, 1)
	go func() { errc <- httpSrv.Serve(ln) }()
	log.Info("remora is up", "version", version.Version, "url", orStr(*publicURL, localURL), "data", *dataDir, "ui", web.FS() != nil, "mcp", !*noMCP)

	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	log.Info("shutting down — waiting for in-flight requests")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutdownCtx)
}

func localAddr(a net.Addr) string {
	host, port, _ := net.SplitHostPort(a.String())
	if host == "" || host == "::" || host == "0.0.0.0" {
		host = "localhost"
	}
	return net.JoinHostPort(host, port)
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// bootstrapAdmin creates the first admin token, Jenkins-style: printed once
// and saved to <data>/initial-admin-token (0600).
func bootstrapAdmin(ctx context.Context, st *store.Store, dataDir string) error {
	n, err := st.CountAdminTokens(ctx)
	if err != nil || n > 0 {
		return err
	}
	tok, _, err := st.CreateAPIToken(ctx, "admin", store.ScopeAdmin)
	if err != nil {
		return err
	}
	path := filepath.Join(dataDir, "initial-admin-token")
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return err
	}
	bar := strings.Repeat("─", 64)
	fmt.Fprintf(os.Stderr, "\n%s\n  First run: an admin token was created. Sign in with:\n\n    %s\n\n  (also saved to %s — delete it once you've stored it)\n%s\n\n", bar, tok, path, bar)
	return nil
}

// ---------- agent ----------

func defaultAgentHome() string {
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
		return "/var/lib/remora"
	}
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "Remora")
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".remora")
}

func runAgent(args []string) error {
	home := env("REMORA_AGENT_HOME", defaultAgentHome())
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	server := fs.String("server", env("REMORA_SERVER", ""), "server URL (REMORA_SERVER)")
	join := fs.String("join", env("REMORA_JOIN_TOKEN", ""), "join token from the UI, only needed the first time (REMORA_JOIN_TOKEN)")
	name := fs.String("name", env("REMORA_AGENT_NAME", ""), "machine name (default: hostname)")
	labels := fs.String("labels", env("REMORA_AGENT_LABELS", ""), "extra labels, comma separated (os, arch and docker are detected)")
	cfgPath := fs.String("config", filepath.Join(home, "agent.json"), "where the agent's credentials are stored")
	workDir := fs.String("workdir", filepath.Join(home, "work"), "where job workspaces are created")
	slots := fs.Int("slots", 1, "jobs to run in parallel (also set the machine's concurrency in the UI)")
	registerOnly := fs.Bool("register-only", false, "register and exit (used by the install script)")
	logLevel := fs.String("log-level", env("REMORA_LOG_LEVEL", "info"), "log level")
	_ = fs.Parse(args)

	log := newLogger(*logLevel, "text")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a, err := agent.Start(ctx, agent.Options{
		Server: *server, JoinToken: *join, Name: *name, Labels: engine.SplitLabels(*labels),
		ConfigPath: *cfgPath, WorkDir: *workDir, Slots: *slots, Log: log,
	})
	if err != nil {
		return err
	}
	if *registerOnly {
		return nil
	}
	return a.Run(ctx)
}

// ---------- validate ----------

func runValidate(args []string) error {
	path := pipeline.DefaultPath
	if len(args) > 0 {
		path = args[0]
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	pl, problems := pipeline.Parse(data)
	for _, p := range problems {
		fmt.Printf("%s:%d:%d: %s: %s\n", path, p.Line, p.Column, p.Severity, p.Message)
	}
	if problems.HasErrors() {
		return fmt.Errorf("%s is invalid", path)
	}
	fmt.Printf("%s is valid: %d jobs in %d stages\n", path, len(pl.Jobs), len(pl.Stages()))
	for i, st := range pl.Stages() {
		var keys []string
		for _, j := range st {
			keys = append(keys, j.Key)
		}
		fmt.Printf("  stage %d: %s\n", i+1, strings.Join(keys, ", "))
	}
	return nil
}

// ---------- token ----------

func runToken(args []string) error {
	if len(args) == 0 || args[0] != "create" {
		return errors.New(`usage: remora token create --name NAME --scope read|write|admin`)
	}
	fs := flag.NewFlagSet("token create", flag.ExitOnError)
	name := fs.String("name", "", "who will use the token")
	scope := fs.String("scope", store.ScopeRead, "read, write or admin")
	dataDir := fs.String("data", env("REMORA_DATA_DIR", "./data"), "data directory")
	_ = fs.Parse(args[1:])
	if *name == "" {
		return errors.New("--name is required")
	}
	if *scope != store.ScopeRead && *scope != store.ScopeWrite && *scope != store.ScopeAdmin {
		return errors.New("--scope must be read, write or admin")
	}
	st, err := store.Open(filepath.Join(*dataDir, "remora.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	tok, _, err := st.CreateAPIToken(context.Background(), *name, *scope)
	if err != nil {
		return err
	}
	fmt.Println(tok)
	return nil
}

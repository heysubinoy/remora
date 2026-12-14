package api

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"text/template"
	"time"

	"github.com/heysubinoy/remora/internal/pipeline"
	"github.com/heysubinoy/remora/internal/version"
)

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.St.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "database": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready", "version": version.Version})
}

// metrics exposes Prometheus text format without pulling in a client library.
func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	builds, err := s.St.CountBuildsByStatus(ctx)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	jobs, _ := s.St.CountJobsByStatus(ctx)
	ms, _ := s.St.ListMachines(ctx)
	var on, off, paused int
	for _, m := range ms {
		switch {
		case m.Paused:
			paused++
		case online(m):
			on++
		default:
			off++
		}
	}
	oldest := 0.0
	if q, err := s.St.QueuedJobs(ctx); err == nil && len(q) > 0 && q[0].QueuedAt != nil {
		oldest = time.Since(*q[0].QueuedAt).Seconds()
	}
	fmt.Fprintln(w, "# HELP remora_builds Builds by status.")
	fmt.Fprintln(w, "# TYPE remora_builds gauge")
	for st, n := range builds {
		fmt.Fprintf(w, "remora_builds{status=%q} %d\n", st, n)
	}
	fmt.Fprintln(w, "# HELP remora_jobs Jobs by status.")
	fmt.Fprintln(w, "# TYPE remora_jobs gauge")
	for st, n := range jobs {
		fmt.Fprintf(w, "remora_jobs{status=%q} %d\n", st, n)
	}
	fmt.Fprintln(w, "# HELP remora_machines Machines by state.")
	fmt.Fprintln(w, "# TYPE remora_machines gauge")
	fmt.Fprintf(w, "remora_machines{state=\"online\"} %d\nremora_machines{state=\"offline\"} %d\nremora_machines{state=\"paused\"} %d\n", on, off, paused)
	fmt.Fprintln(w, "# HELP remora_queue_oldest_seconds Age of the oldest job waiting for a machine.")
	fmt.Fprintln(w, "# TYPE remora_queue_oldest_seconds gauge")
	fmt.Fprintf(w, "remora_queue_oldest_seconds %.1f\n", oldest)
	fmt.Fprintf(w, "# TYPE remora_info gauge\nremora_info{version=%q} 1\n", version.Version)
}

func (s *Server) pipelineSchema(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/schema+json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(pipeline.JSONSchema)
}

// ---------- agent install ----------

var installShTmpl = template.Must(template.New("sh").Parse(`#!/bin/sh
# Remora agent installer — fetched from {{.Server}}
set -eu
SERVER="{{.Server}}"
JOIN="" NAME="" LABELS=""
while [ $# -gt 0 ]; do
  case "$1" in
    --join) JOIN="$2"; shift 2 ;;
    --name) NAME="$2"; shift 2 ;;
    --labels) LABELS="$2"; shift 2 ;;
    *) echo "remora: unknown option $1" >&2; exit 1 ;;
  esac
done
[ -n "$JOIN" ] || { echo "usage: curl -fsSL $SERVER/install.sh | sh -s -- --join <token>" >&2; exit 1; }

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "remora: unsupported CPU $(uname -m)" >&2; exit 1 ;;
esac

if [ "$(id -u)" = 0 ]; then BIN=/usr/local/bin; else BIN="$HOME/.local/bin"; fi
mkdir -p "$BIN"
echo "→ downloading remora ($os/$arch) to $BIN"
curl -fsSL "$SERVER/download/remora-$os-$arch" -o "$BIN/remora.tmp"
chmod +x "$BIN/remora.tmp" && mv "$BIN/remora.tmp" "$BIN/remora"

echo "→ registering with $SERVER"
set -- --server "$SERVER" --join "$JOIN"
[ -n "$NAME" ] && set -- "$@" --name "$NAME"
[ -n "$LABELS" ] && set -- "$@" --labels "$LABELS"
"$BIN/remora" agent "$@" --register-only

if [ "$(id -u)" = 0 ] && command -v systemctl >/dev/null 2>&1; then
  cat > /etc/systemd/system/remora-agent.service <<UNIT
[Unit]
Description=Remora agent
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=$BIN/remora agent
Restart=always
RestartSec=5
Environment=HOME=/root

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable --now remora-agent
  echo "✓ remora-agent is running (systemctl status remora-agent)"
else
  nohup "$BIN/remora" agent >"$HOME/.remora/agent.log" 2>&1 &
  echo "✓ agent started in the background (log: ~/.remora/agent.log)"
  echo "  run as root to install it as a systemd service instead"
fi
`))

var installPs1Tmpl = template.Must(template.New("ps1").Parse(`# Remora agent installer for Windows — fetched from {{.Server}}
param([Parameter(Mandatory=$true)][string]$Join, [string]$Name = $env:COMPUTERNAME.ToLower(), [string]$Labels = "")
$ErrorActionPreference = "Stop"
$Server = "{{.Server}}"
$arch = if ([Environment]::Is64BitOperatingSystem) { if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" } } else { throw "32-bit Windows is not supported" }
$dir = Join-Path $env:LOCALAPPDATA "Remora"
New-Item -ItemType Directory -Force -Path $dir | Out-Null
$exe = Join-Path $dir "remora.exe"
Write-Host "-> downloading remora (windows/$arch) to $exe"
Invoke-WebRequest -UseBasicParsing "$Server/download/remora-windows-$arch.exe" -OutFile $exe
Write-Host "-> registering with $Server"
$agentArgs = @("agent", "--server", $Server, "--join", $Join, "--name", $Name, "--register-only")
if ($Labels) { $agentArgs += @("--labels", $Labels) }
& $exe @agentArgs
if ($LASTEXITCODE -ne 0) { throw "registration failed" }
$action = New-ScheduledTaskAction -Execute $exe -Argument "agent"
$trigger = New-ScheduledTaskTrigger -AtLogOn
Register-ScheduledTask -TaskName "RemoraAgent" -Action $action -Trigger $trigger -Description "Remora agent" -Force | Out-Null
Start-ScheduledTask -TaskName "RemoraAgent"
Write-Host "OK: Remora agent is running (scheduled task 'RemoraAgent')"
`))

func (s *Server) installSh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	_ = installShTmpl.Execute(w, map[string]string{"Server": s.publicURL(r)})
}

func (s *Server) installPs1(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_ = installPs1Tmpl.Execute(w, map[string]string{"Server": s.publicURL(r)})
}

var downloadRe = regexp.MustCompile(`^remora-(linux|darwin|windows)-(amd64|arm64)(\.exe)?$`)

// download serves agent binaries: this server's own binary for its own
// platform, others from the downloads directory (release artifacts).
func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	m := downloadRe.FindStringSubmatch(file)
	if m == nil {
		writeErr(w, http.StatusNotFound, "unknown download")
		return
	}
	if s.Cfg.DownloadsDir != "" {
		p := filepath.Join(s.Cfg.DownloadsDir, file)
		if _, err := os.Stat(p); err == nil {
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeFile(w, r, p)
			return
		}
	}
	if m[1] == runtime.GOOS && m[2] == runtime.GOARCH {
		exe, err := os.Executable()
		if err == nil {
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeFile(w, r, exe)
			return
		}
	}
	writeErr(w, http.StatusNotFound, fmt.Sprintf("no %s/%s build on this server — put %s in REMORA_DOWNLOADS_DIR (see the release page)", m[1], m[2], file))
}

// ---------- embedded UI ----------

func (s *Server) serveUI(w http.ResponseWriter, r *http.Request) {
	if s.UI == nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "Remora API is running. The web UI was not built into this binary (run `make ui`).")
		return
	}
	p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if p == "" {
		p = "index.html"
	}
	if f, err := s.UI.Open(p); err == nil {
		st, _ := f.Stat()
		f.Close()
		if !st.IsDir() {
			if strings.HasPrefix(p, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			http.ServeFileFS(w, r, s.UI, p)
			return
		}
	}
	if strings.Contains(path.Base(p), ".") {
		http.NotFound(w, r)
		return
	}
	// SPA route: serve the shell.
	w.Header().Set("Cache-Control", "no-cache")
	b, err := fs.ReadFile(s.UI, "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b)
}

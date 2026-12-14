package runner

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/heysubinoy/remora/internal/protocol"
)

// Local runs steps as processes on this machine.
type Local struct {
	WorkDir string // parent of per-job workspaces
	Keep    bool   // keep workspaces after the job (debugging)
}

func (l *Local) dir(a *protocol.Assignment) string {
	return filepath.Join(l.WorkDir, a.Pipeline, a.JobID)
}

func (l *Local) Prepare(ctx context.Context, a *protocol.Assignment, source io.Reader) error {
	dir := l.dir(a)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if source == nil {
		return nil
	}
	return ExtractTarGz(source, dir)
}

func (l *Local) Cleanup(a *protocol.Assignment) {
	if !l.Keep {
		_ = os.RemoveAll(l.dir(a))
	}
}

func (l *Local) Run(ctx context.Context, a *protocol.Assignment, stepIdx int, script string, env map[string]string, out io.Writer) (int, error) {
	dir := l.dir(a)
	var cmd *exec.Cmd
	var containerName string
	if a.Image != "" {
		docker, err := exec.LookPath("docker")
		if err != nil {
			return -1, fmt.Errorf("job uses image %q but docker is not installed on this machine", a.Image)
		}
		containerName = fmt.Sprintf("remora-%s-%d", a.JobID, stepIdx)
		abs, _ := filepath.Abs(dir)
		args := []string{"run", "--rm", "-i", "--name", containerName, "-v", abs + ":/workspace", "-w", "/workspace"}
		for k := range env {
			if ValidEnvName(k) {
				args = append(args, "-e", k) // value comes from our env, never argv
			}
		}
		args = append(args, a.Image, "sh", "-e", "-c", script)
		cmd = exec.CommandContext(ctx, docker, args...)
	} else {
		name, args := hostShell(script)
		cmd = exec.CommandContext(ctx, name, args...)
	}
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), SortedEnv(env)...)
	cmd.Stdout, cmd.Stderr = out, out
	setProcessGroup(cmd)
	cmd.Cancel = func() error {
		if containerName != "" {
			_ = exec.Command("docker", "kill", containerName).Run()
		}
		return killProcessGroup(cmd)
	}
	cmd.WaitDelay = 10 * time.Second

	if err := cmd.Start(); err != nil {
		return -1, fmt.Errorf("%w: %v", ErrStartFailed, err)
	}
	err := cmd.Wait()
	if err == nil {
		return 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	if ctx.Err() != nil {
		return -1, nil
	}
	return -1, err
}

// hostShell picks bash, then sh; on Windows without bash, PowerShell.
func hostShell(script string) (string, []string) {
	if p, err := exec.LookPath("bash"); err == nil && !isWSLLauncher(p) {
		return p, []string{"-e", "-o", "pipefail", "-c", script}
	}
	if p, err := exec.LookPath("sh"); err == nil {
		return p, []string{"-e", "-c", script}
	}
	if runtime.GOOS == "windows" {
		return "powershell.exe", []string{"-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference='Stop'; " + script}
	}
	return "/bin/sh", []string{"-e", "-c", script}
}

// On Windows, C:\Windows\System32\bash.exe launches WSL, not Git Bash.
func isWSLLauncher(p string) bool {
	return runtime.GOOS == "windows" && strings.Contains(strings.ToLower(p), `\windows\system32\`)
}

// ExtractTarGz unpacks a gzipped tarball into dir, refusing entries that
// would escape it.
func ExtractTarGz(r io.Reader, dir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("source archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("source archive: %w", err)
		}
		target := filepath.Join(root, filepath.FromSlash(h.Name))
		if target != root && !strings.HasPrefix(target, root+string(os.PathSeparator)) {
			return fmt.Errorf("source archive: entry %q escapes the workspace", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o777|0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			f.Close()
		case tar.TypeSymlink:
			// Allow only links that stay inside the workspace.
			dest := h.Linkname
			if !filepath.IsAbs(dest) {
				dest = filepath.Join(filepath.Dir(target), dest)
			}
			if filepath.IsAbs(h.Linkname) || !strings.HasPrefix(filepath.Clean(dest), root+string(os.PathSeparator)) {
				continue
			}
			_ = os.MkdirAll(filepath.Dir(target), 0o755)
			_ = os.Symlink(h.Linkname, target)
		}
	}
}

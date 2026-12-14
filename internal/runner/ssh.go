package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/heysubinoy/remora/internal/protocol"
	"golang.org/x/crypto/ssh"
)

// SSHTarget is an agentless machine reached over SSH.
type SSHTarget struct {
	Host       string
	Port       int
	User       string
	PrivateKey string // PEM
	HostKey    string // pinned SHA256 fingerprint; required
}

// ErrHostKeyMismatch means the server presented a different key than pinned.
var ErrHostKeyMismatch = errors.New("host key does not match the pinned fingerprint — possible man-in-the-middle; re-verify the machine in Remora")

func (t SSHTarget) addr() string {
	port := t.Port
	if port == 0 {
		port = 22
	}
	return net.JoinHostPort(t.Host, strconv.Itoa(port))
}

func (t SSHTarget) config(hostKeyCB ssh.HostKeyCallback) (*ssh.ClientConfig, error) {
	signer, err := ssh.ParsePrivateKey([]byte(t.PrivateKey))
	if err != nil {
		var pp *ssh.PassphraseMissingError
		if errors.As(err, &pp) {
			return nil, errors.New("private key is passphrase-protected — use a dedicated key without a passphrase (it is encrypted at rest in Remora)")
		}
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	return &ssh.ClientConfig{User: t.User, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: hostKeyCB, Timeout: 15 * time.Second}, nil
}

// Dial connects, enforcing the pinned host key.
func (t SSHTarget) Dial(ctx context.Context) (*ssh.Client, error) {
	if t.HostKey == "" {
		return nil, errors.New("no pinned host key — verify the machine first")
	}
	cfg, err := t.config(func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if ssh.FingerprintSHA256(key) != t.HostKey {
			return ErrHostKeyMismatch
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 15 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", t.addr())
	if err != nil {
		return nil, err
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, t.addr(), cfg)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// ProbeResult is what the UI shows the user to confirm before pinning.
type ProbeResult struct {
	Fingerprint string   `json:"fingerprint"`
	KeyType     string   `json:"keyType"`
	OS          string   `json:"os"`
	Arch        string   `json:"arch"`
	Hostname    string   `json:"hostname"`
	AutoLabels  []string `json:"autoLabels"`
}

// Probe connects without a pinned key, records the host key, and gathers
// facts. The caller must show the fingerprint to a human before trusting it.
func (t SSHTarget) Probe(ctx context.Context) (*ProbeResult, error) {
	var res ProbeResult
	cfg, err := t.config(func(_ string, _ net.Addr, key ssh.PublicKey) error {
		res.Fingerprint = ssh.FingerprintSHA256(key)
		res.KeyType = key.Type()
		if t.HostKey != "" && res.Fingerprint != t.HostKey {
			return ErrHostKeyMismatch
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 15 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", t.addr())
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s: %w", t.addr(), err)
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, t.addr(), cfg)
	if err != nil {
		conn.Close()
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, fmt.Errorf("%s rejected the key for user %q — add the public key to ~/.ssh/authorized_keys", t.addr(), t.User)
		}
		return nil, err
	}
	client := ssh.NewClient(c, chans, reqs)
	defer client.Close()
	out, err := runCapture(client, "uname -s; uname -m; hostname; command -v docker >/dev/null 2>&1 && echo docker || echo -")
	if err == nil {
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) >= 4 {
			res.OS = strings.ToLower(strings.TrimSpace(lines[0]))
			res.Arch = normArch(strings.TrimSpace(lines[1]))
			res.Hostname = strings.TrimSpace(lines[2])
			res.AutoLabels = []string{res.OS, res.Arch, "ssh"}
			if strings.TrimSpace(lines[3]) == "docker" {
				res.AutoLabels = append(res.AutoLabels, "docker")
			}
		}
	}
	return &res, nil
}

func normArch(a string) string {
	switch a {
	case "x86_64":
		return "amd64"
	case "aarch64":
		return "arm64"
	}
	return a
}

func runCapture(c *ssh.Client, cmd string) (string, error) {
	s, err := c.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	var b bytes.Buffer
	s.Stdout = &b
	err = s.Run(cmd)
	return b.String(), err
}

// SSH runs steps on a remote machine.
type SSH struct {
	Target SSHTarget
	client *ssh.Client
}

func (s *SSH) dir(a *protocol.Assignment) string {
	return ".remora/work/" + a.Pipeline + "/" + a.JobID
}

func (s *SSH) Prepare(ctx context.Context, a *protocol.Assignment, source io.Reader) error {
	c, err := s.Target.Dial(ctx)
	if err != nil {
		return err
	}
	s.client = c
	dir := ShellQuote(s.dir(a))
	cmd := "rm -rf " + dir + " && mkdir -p " + dir
	if source != nil {
		cmd += " && tar -xzf - -C " + dir
	}
	sess, err := c.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	if source != nil {
		sess.Stdin = source
	}
	var errb bytes.Buffer
	sess.Stderr = &errb
	if err := sess.Run(cmd); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(errb.String()))
	}
	return nil
}

func (s *SSH) Run(ctx context.Context, a *protocol.Assignment, stepIdx int, script string, env map[string]string, out io.Writer) (int, error) {
	if s.client == nil {
		return -1, errors.New("not connected")
	}
	sess, err := s.client.NewSession()
	if err != nil {
		return -1, err
	}
	defer sess.Close()

	// The script travels on stdin, never in the command line, so it needs no
	// quoting and cannot break out of a heredoc.
	var prelude strings.Builder
	for _, kv := range SortedEnv(env) {
		k, v, _ := strings.Cut(kv, "=")
		if ValidEnvName(k) {
			prelude.WriteString("export " + k + "=" + ShellQuote(v) + "\n")
		}
	}
	dir := ShellQuote(s.dir(a))
	var remote string
	if a.Image != "" {
		name := fmt.Sprintf("remora-%s-%d", a.JobID, stepIdx)
		envFlags := ""
		for k := range env {
			if ValidEnvName(k) {
				envFlags += " -e " + k
			}
		}
		remote = "cd " + dir + " && docker run --rm -i --name " + name + " -v \"$PWD\":/workspace -w /workspace" + envFlags + " " + ShellQuote(a.Image) + " sh -e -s"
		// env must exist in the outer shell for `-e KEY` to forward it
		if exports := strings.TrimSpace(prelude.String()); exports != "" {
			remote = strings.ReplaceAll(exports, "\n", "; ") + "; " + remote
		}
		prelude.Reset()
	} else {
		remote = "cd " + dir + " && (command -v bash >/dev/null 2>&1 && exec bash -e -o pipefail -s || exec sh -e -s)"
	}
	sess.Stdin = strings.NewReader(prelude.String() + script + "\n")
	sess.Stdout, sess.Stderr = out, out
	if err := sess.Start(remote); err != nil {
		return -1, fmt.Errorf("%w: %v", ErrStartFailed, err)
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return 0, nil
		}
		var exit *ssh.ExitError
		if errors.As(err, &exit) {
			return exit.ExitStatus(), nil
		}
		return -1, err
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGKILL)
		sess.Close()
		if a.Image != "" {
			if k, err := s.client.NewSession(); err == nil {
				_ = k.Run(fmt.Sprintf("docker kill remora-%s-%d >/dev/null 2>&1", a.JobID, stepIdx))
				k.Close()
			}
		}
		<-done
		return -1, nil
	}
}

func (s *SSH) Cleanup(a *protocol.Assignment) {
	if s.client == nil {
		return
	}
	if sess, err := s.client.NewSession(); err == nil {
		_ = sess.Run("rm -rf " + ShellQuote(s.dir(a)))
		sess.Close()
	}
	s.client.Close()
	s.client = nil
}

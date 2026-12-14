package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/heysubinoy/remora/internal/agent"
	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
)

const demoPipeline = `version: 1
name: storefront

# Build every push to main and every pull request into it.
# Lint and tests run in parallel.
on:
  push:
    branches: [main]
  pull_request:

env:
  APP: storefront

jobs:
  lint:
    name: Lint
    steps:
      - name: Check formatting
        run: |
          echo "Checking $APP sources"
          for f in src/*; do echo "  ok  $f"; sleep 0.3; done
      - name: Static analysis
        run: echo "0 issues found"

  test:
    name: Unit tests
    timeout: 10m
    steps:
      - name: Run tests
        run: |
          for suite in cart checkout pricing search; do
            echo "=== RUN   Test_$suite"
            sleep 0.6
            echo "--- PASS: Test_$suite (0.6s)"
          done
          echo "PASS  4 suites"

  build:
    name: Build image
    needs: [lint, test]
    steps:
      - name: Compile
        run: |
          mkdir -p dist
          echo "build $REMORA_SHA" > dist/storefront.txt
          echo "wrote dist/storefront.txt"
      - name: Package
        run: |
          sleep 1
          echo "storefront:$REMORA_BUILD_NUMBER packaged"

  deploy:
    name: Deploy to staging
    needs: build
    if: branch == "main"
    approval: required
    secrets: [DEPLOY_TOKEN]   # set in Settings → Secrets; masked in logs
    steps:
      - run: echo "Deploying storefront build $REMORA_BUILD_NUMBER to staging with token $DEPLOY_TOKEN"
`

// seedDemo makes a first run useful: a local Git repo with a realistic
// pipeline, a built-in machine, and a first build.
func seedDemo(ctx context.Context, e *engine.Engine, dataDir, serverURL string, log *slog.Logger) error {
	ps, err := e.Store.ListPipelines(ctx)
	if err != nil {
		return err
	}
	demoDir := filepath.Join(dataDir, "demo")
	repoDir, _ := filepath.Abs(filepath.Join(demoDir, "storefront"))

	if len(ps) == 0 {
		if err := initDemoRepo(repoDir); err != nil {
			return fmt.Errorf("create demo repo: %w", err)
		}
		p := &store.Pipeline{Name: "Storefront", Slug: "storefront", RepoURL: repoDir, Branch: "main", Path: "remora.yml", ReportStatus: true}
		if err := e.Store.CreatePipeline(ctx, p, nil); err != nil {
			return err
		}
		if hook, err := e.Box.Seal(secret.NewToken("rmw_")); err == nil {
			_ = e.Store.SetWebhookSecret(ctx, p.ID, hook)
		}
		if tok, err := e.Box.Seal("demo-" + secret.NewToken("dpl_")); err == nil {
			_ = e.Store.SetSecret(ctx, p.ID, "DEPLOY_TOKEN", tok, "demo")
		}
		log.Info("demo pipeline created", "repo", repoDir)
		go func() {
			time.Sleep(2 * time.Second) // let the built-in machine come online
			if _, err := e.Trigger(context.Background(), p, engine.TriggerOpts{Trigger: "manual", Actor: "demo"}); err != nil {
				log.Error("demo build", "err", err)
			}
		}()
	}

	// Built-in machine: an agent in this process, talking to our own API
	// exactly like a remote machine would.
	cfgPath := filepath.Join(demoDir, "agent.json")
	if _, err := os.Stat(cfgPath); err != nil {
		tok := secret.NewToken(secret.PrefixAgent)
		m := &store.Machine{Name: "local", Kind: store.MachineAgent, Labels: []string{"builtin"}, Concurrency: 2}
		if err := e.Store.CreateMachine(ctx, m, secret.Hash(tok), nil); err != nil {
			return err
		}
		b, _ := json.MarshalIndent(agent.Config{Server: serverURL, MachineID: m.ID, Name: m.Name, AgentToken: tok}, "", "  ")
		if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
			return err
		}
	} else {
		// The port may differ between runs.
		var c agent.Config
		if b, err := os.ReadFile(cfgPath); err == nil && json.Unmarshal(b, &c) == nil && c.Server != serverURL {
			c.Server = serverURL
			b, _ = json.MarshalIndent(c, "", "  ")
			_ = os.WriteFile(cfgPath, b, 0o600)
		}
	}
	a, err := agent.Start(ctx, agent.Options{ConfigPath: cfgPath, WorkDir: filepath.Join(demoDir, "work"), Slots: 2, Log: log.With("agent", "local")})
	if err != nil {
		return err
	}
	go a.Run(ctx)
	return nil
}

func initDemoRepo(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		return err
	}
	files := map[string]string{
		"remora.yml":      demoPipeline,
		"README.md":       "# Storefront\n\nDemo project for Remora. Edit remora.yml here or in the Remora editor.\n",
		"src/cart.go":     "package src\n\n// Cart holds line items.\ntype Cart struct{ Items []string }\n",
		"src/checkout.go": "package src\n\n// Checkout turns a cart into an order.\nfunc Checkout(c Cart) int { return len(c.Items) }\n",
		"src/pricing.go":  "package src\n\n// Price returns cents for a SKU.\nfunc Price(sku string) int { return 1299 }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(content), 0o644); err != nil {
			return err
		}
	}
	git := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Remora Demo", "GIT_AUTHOR_EMAIL=demo@remora.local", "GIT_COMMITTER_NAME=Remora Demo", "GIT_COMMITTER_EMAIL=demo@remora.local")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %s", args, out)
		}
		return nil
	}
	if err := git("init", "--quiet", "--initial-branch=main"); err != nil {
		return err
	}
	// Allow Remora to push edits from the UI into this non-bare repo.
	if err := git("config", "receive.denyCurrentBranch", "updateInstead"); err != nil {
		return err
	}
	if err := git("add", "."); err != nil {
		return err
	}
	return git("commit", "--quiet", "-m", "Initial storefront pipeline")
}

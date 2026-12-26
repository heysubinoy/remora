# Remora

**A self-hosted build server for machines you own.** Define a pipeline once in
`remora.yml`, run it on any Linux, macOS or Windows box (or over plain SSH),
and edit it as a graph or as YAML — Remora keeps both in sync and commits the
file back to your repository. AI agents can drive it over MCP.

One Go binary: server, web UI, agent and CLI. SQLite by default, no CGO.

![Selecting a job marks its YAML; editing it in the inspector rewrites the file; a build runs live and stops at the approval gate](docs/screenshots/demo.gif)

## Try it in one command

```bash
make ui build            # or: cd web && npm ci && npm run build; go build -o bin/remora ./cmd/remora
./bin/remora server --demo
```

`--demo` creates a sample Git repository with a four-job pipeline, starts a
built-in machine, and runs the first build. The admin token is printed once
(and saved to `data/initial-admin-token`). Open <http://localhost:8080>.

## What it does

| | |
|---|---|
| **Pipelines as code, edited visually** | `remora.yml` lives in your repo. The editor shows the job graph and the YAML side by side: select a job and its lines are marked; drag between jobs to add a dependency and watch `needs:` get written. Edits keep your comments and formatting, are validated by the server, and are committed to Git with a compare-and-swap on the base commit — concurrent edits are refused, never overwritten. |
| **One-line machines** | `curl …/install.sh \| sh -s -- --join rmj_…` on Linux/macOS, a PowerShell one-liner on Windows, or a Docker command. The agent only makes **outbound** HTTPS requests (long-poll), so it works behind NAT and firewalls. OS, CPU and Docker are detected as labels. |
| **Agentless SSH machines** | Paste a key, test the connection, **verify the host-key fingerprint**, done. Remora pins the key and runs jobs over SSH with nothing installed. |
| **Label routing** | `runs-on: [linux, gpu]` picks machines that have every label (a machine's name is a label too). The UI warns when no machine can run a job — in the editor *and* on the Machines page. |
| **Real scheduling** | Jobs form a DAG; independent jobs run in parallel. Approval gates (`approval: required`), conditions (`if: branch == "main"`), job and step timeouts, per-machine concurrency, pause/resume, cancel, rebuild from the same commit. |
| **Live everything** | Builds, machines and logs stream over Server-Sent Events. Logs are split by step, colored, resumable by byte offset. |
| **GitHub & GitLab connector** | Every pipeline gets a webhook URL and secret: paste them into GitHub, GitLab, Gitea or Forgejo and builds start on push. Deliveries are verified (HMAC-SHA256 or token), redeliveries never double-build, and the last delivery is shown in settings. Build results flow back as **commit statuses** (`remora/<pipeline>`) on commits and pull requests, with a link to the build. Hosts without webhooks still work by polling. |
| **Secrets** | Per-pipeline, encrypted, write-only: the API never returns a value. A job gets only the secrets it lists (`secrets: [NPM_TOKEN]`), as environment variables, and values are masked as `***` in logs, even when split across output chunks. A build that needs a missing secret fails up front with a link to fix it, and the editor warns as you type. |
| **Pull-request builds** | `on: pull_request` builds every PR's head commit (GitHub, GitLab merge requests, Gitea) and reports the result on the PR. Pull requests **from forks** are untrusted: they wait for a person to approve them and never receive secrets. A new commit on a PR cancels its older unfinished builds. |
| **MCP for AI agents** | `/mcp` (streamable HTTP) exposes `list_pipelines`, `get_build`, `tail_logs`, `trigger_build`, `commit_pipeline` and more. Agents use normal API tokens; a **read** token can investigate failures but change nothing. |
| **Operable** | `/healthz`, `/readyz`, Prometheus `/metrics`, structured JSON logs, graceful shutdown, crash-safe state: a restarted server resumes unfinished builds; jobs on machines that vanish are failed after 45 s. |

## The pipeline format

```yaml
version: 1

on:
  push:
    branches: [main]        # builds on new commits (webhook, or polling for any Git host)
  pull_request:             # build pull requests into main (via the webhook)

env:
  GO_VERSION: "1.26"        # every job sees this

jobs:
  test:
    runs-on: [linux]        # machine must have every label; omit to run anywhere
    timeout: 20m
    steps:
      - go vet ./...        # shorthand for { run: ... }
      - name: Unit tests
        run: go test -race ./...

  image:
    needs: test
    image: golang:1.26      # run steps in a container (machine needs Docker)
    steps:
      - run: make image

  deploy:
    needs: [image]
    if: branch == "main"    # variables: branch, trigger, sha, pipeline
    approval: required      # a person approves in the UI (or via the API)
    secrets: [DEPLOY_KEY]   # from Settings → Secrets; exported as env, masked in logs
    steps:
      - run: ./deploy.sh
```

Steps run with `bash -e -o pipefail` (or `sh -e`). Every step gets `CI`,
`REMORA_PIPELINE`, `REMORA_BUILD_NUMBER`, `REMORA_JOB`, `REMORA_BRANCH`,
`REMORA_SHA` and `REMORA_TRIGGER` (plus `REMORA_PR` and `REMORA_BASE_BRANCH` in
pull-request builds). Validate locally with `remora validate`.
A JSON Schema for editor autocomplete is served at `/api/v1/schema/pipeline.json`.

This repository builds itself — see [`remora.yml`](remora.yml).

## Architecture

```mermaid
flowchart LR
  subgraph server["remora server"]
    UI["Web UI (React, embedded)"] --- API["HTTP API + SSE"]
    MCP["/mcp"] --- ENG
    API --- ENG["Scheduler engine"]
    ENG --- DB[("SQLite")]
    ENG --- LOGS[("Job logs")]
    ENG --- GIT["Git mirrors"]
    ENG --- SSHPOOL["SSH connector"]
  end
  REPO[("Your Git repo")] <-- "read remora.yml · commit edits" --> GIT
  REPO -- "push webhook" --> API
  ENG -- "commit status" --> REPO
  AGENT1["remora agent (Linux)"] -- "outbound long-poll" --> API
  AGENT2["remora agent (Windows)"] -- "outbound long-poll" --> API
  SSHPOOL -- "ssh, pinned host key" --> HOST["SSH host"]
  LLM["AI agent"] -- "MCP + token" --> MCP
```

- **One source of truth.** The pipeline file is parsed by one Go package
  (`internal/pipeline`) used by builds, the API's validation, MCP and the CLI.
  The UI edits a comment-preserving YAML document; the graph is derived from
  the text, never the other way round.
- **The database is the queue.** Jobs are leased with an atomic update, so
  nothing is lost on restart. State transitions are serialized; a reaper fails
  jobs whose machine stops heart-beating.
- **Machines never get repository credentials.** They download a tarball of the
  exact commit from the server.

| Package | Responsibility |
|---|---|
| `cmd/remora` | CLI entrypoint: `server`, `agent`, `validate`, `token` |
| `internal/pipeline` | `remora.yml` parser, validator (line-accurate problems), DAG, `if:` language |
| `internal/engine` | builds, dependency resolution, leasing, approvals, cancel, reaper, push poller |
| `internal/store` | SQLite schema and queries (pure Go driver) |
| `internal/api` | REST + SSE, auth, agent protocol, install scripts, metrics, embedded UI |
| `internal/mcp` | MCP server (official Go SDK) |
| `internal/agent` · `internal/runner` | the agent, and step execution (local, Docker, SSH) |
| `internal/repo` | Git mirrors, conflict-safe commits via plumbing, source archives |
| `internal/forge` | GitHub/GitLab detection, webhook verification and parsing, commit-status reporter |
| `web/` | React UI; design system in [`DESIGN.md`](DESIGN.md) |

## Security model

- **Every endpoint is authenticated** except health, metrics, install scripts,
  the schema, and webhooks (which must carry a valid HMAC signature or token for
  that pipeline's secret). Tokens are scoped `read` / `write` / `admin`, shown once, and
  stored as SHA-256 hashes. Browser sessions use an HttpOnly, `SameSite=Strict`
  cookie plus an Origin check on writes; login is rate-limited.
- **Secrets at rest** (SSH keys, repo tokens, webhook secrets) are encrypted with AES-256-GCM.
  Set `REMORA_SECRET_KEY` (32 bytes, base64) in production; otherwise a key is
  generated in the data directory.
- **SSH host keys are pinned** after a human verifies the fingerprint — no
  `InsecureIgnoreHostKey`.
- **No shell injection paths:** scripts are sent on stdin (never interpolated
  into a command line), env values are shell-quoted, repo URLs/branches/paths
  are validated before reaching git, archives are extracted with path-traversal
  checks, and git credentials travel in environment-provided headers, never in
  argv or config files.
- Agents can only report on jobs leased to them.
- **Secrets** are decrypted only when a machine takes a job that lists them,
  are masked in logs by the runner, and are never sent to builds of pull
  requests from forks, which also wait for human approval before running.

## Running in production

```bash
docker compose up -d                     # server on :8080, data in a volume
docker compose logs server | grep -A2 "admin token"
```

| Variable | Default | |
|---|---|---|
| `REMORA_ADDR` | `:8080` | listen address |
| `REMORA_DATA_DIR` | `./data` | database, logs, repo mirrors |
| `REMORA_PUBLIC_URL` | from request | URL machines use (put your HTTPS URL here) |
| `REMORA_SECRET_KEY` | generated | AES key for secrets at rest |
| `REMORA_POLL_INTERVAL` | `60s` | how often to check repos for new commits (`0` disables) |
| `REMORA_SECURE_COOKIES` | `false` | set `true` behind HTTPS |
| `REMORA_LOG_FORMAT` | `text` | `json` for log pipelines |
| `REMORA_DOWNLOADS_DIR` | — | agent binaries for other platforms (from `make release`) |

Put Remora behind a TLS-terminating proxy (Caddy, nginx). Back up the data
directory; it is the whole state.

## Connecting GitHub or GitLab

Open a pipeline's **Settings**. The *Webhook* section has a link straight to
the repository's webhook page, the payload URL and the secret:

- **GitHub / Gitea / Forgejo:** content type `application/json`, secret as
  shown, events *Pushes* and *Pull requests*. Deliveries are checked against
  `X-Hub-Signature-256`.
- **GitLab:** paste the secret into *Secret token*, trigger on *Push events* and
  *Merge request events*.
- **Anything else:** `POST /hooks/<id>` with `{"ref": "refs/heads/main"}` and
  an `X-Remora-Token: <secret>` header.

To show results on commits and pull requests, give the pipeline an access
token that can write commit statuses (GitHub fine-grained: *Commit statuses:
Read and write*; GitLab: `api` scope). Remora posts `pending`, `success`,
`failure` or `error` as `remora/<pipeline>`, linking to the build. Set
`REMORA_PUBLIC_URL` so the links point at your public address.

![Webhook and commit-status settings](docs/screenshots/webhook.png)

## Connecting an AI agent

Create a **read** token in Settings, then:

```bash
claude mcp add --transport http remora https://ci.example.com/mcp \
  --header "Authorization: Bearer rmr_…"
```

Ask it *"why did the last storefront build fail?"* — it calls `get_build`,
then `tail_logs` with `contains: "error"`. With a **write** token it can
`commit_pipeline` (validated, compare-and-swap, real Git commit) and
`trigger_build`.

## Development

```bash
make test            # go vet, go test -race, UI typecheck + tests + WCAG contrast check
make dev             # demo server on :8099 + Vite with hot reload on :5173
make release         # cross-compiled binaries in dist/
```

## Roadmap

- Kubernetes and ephemeral cloud runners (a pod / VM per job)
- PostgreSQL storage and multiple server replicas
- Artifacts and caches between jobs

## License

MIT

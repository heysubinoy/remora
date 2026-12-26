// Package store persists Remora state in SQLite (pure Go driver, no CGO).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/heysubinoy/remora/internal/pipeline"
	"github.com/heysubinoy/remora/internal/secret"
	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned on unique-constraint violations.
var ErrConflict = errors.New("already exists")

type Store struct {
	db *sql.DB
}

// Open opens (and migrates) the SQLite database at path.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite allows one writer; a single connection removes SQLITE_BUSY races
	// and makes every transaction serializable. Plenty for one server.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Ping checks the database is reachable (used by /readyz).
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

const schema = `
CREATE TABLE IF NOT EXISTS pipelines (
  id TEXT PRIMARY KEY,
  slug TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  repo_url TEXT NOT NULL,
  repo_token BLOB,
  branch TEXT NOT NULL DEFAULT 'main',
  path TEXT NOT NULL DEFAULT 'remora.yml',
  webhook_secret BLOB,
  report_status INTEGER NOT NULL DEFAULT 1,
  last_sha TEXT NOT NULL DEFAULT '',
  next_number INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS builds (
  id TEXT PRIMARY KEY,
  pipeline_id TEXT NOT NULL REFERENCES pipelines(id) ON DELETE CASCADE,
  number INTEGER NOT NULL,
  status TEXT NOT NULL,
  trigger TEXT NOT NULL,
  actor TEXT NOT NULL DEFAULT '',
  branch TEXT NOT NULL DEFAULT '',
  sha TEXT NOT NULL DEFAULT '',
  message TEXT NOT NULL DEFAULT '',
  author TEXT NOT NULL DEFAULT '',
  yaml TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  started_at INTEGER,
  finished_at INTEGER,
  pr_number INTEGER NOT NULL DEFAULT 0,
  base_branch TEXT NOT NULL DEFAULT '',
  untrusted INTEGER NOT NULL DEFAULT 0,
  UNIQUE (pipeline_id, number)
);
CREATE INDEX IF NOT EXISTS builds_created ON builds (created_at DESC);
CREATE INDEX IF NOT EXISTS builds_status ON builds (status);
CREATE TABLE IF NOT EXISTS jobs (
  id TEXT PRIMARY KEY,
  build_id TEXT NOT NULL REFERENCES builds(id) ON DELETE CASCADE,
  key TEXT NOT NULL,
  name TEXT NOT NULL,
  seq INTEGER NOT NULL,
  status TEXT NOT NULL,
  needs TEXT NOT NULL DEFAULT '[]',
  runs_on TEXT NOT NULL DEFAULT '[]',
  image TEXT NOT NULL DEFAULT '',
  env TEXT NOT NULL DEFAULT '{}',
  steps TEXT NOT NULL DEFAULT '[]',
  timeout_secs INTEGER NOT NULL DEFAULT 3600,
  if_expr TEXT NOT NULL DEFAULT '',
  approval INTEGER NOT NULL DEFAULT 0,
  approved_by TEXT NOT NULL DEFAULT '',
  machine_id TEXT NOT NULL DEFAULT '',
  exit_code INTEGER,
  error TEXT NOT NULL DEFAULT '',
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  queued_at INTEGER,
  started_at INTEGER,
  finished_at INTEGER,
  heartbeat_at INTEGER,
  secrets TEXT NOT NULL DEFAULT '[]',
  UNIQUE (build_id, key)
);
CREATE TABLE IF NOT EXISTS pipeline_secrets (
  pipeline_id TEXT NOT NULL REFERENCES pipelines(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  value BLOB NOT NULL,
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (pipeline_id, name)
);
CREATE INDEX IF NOT EXISTS jobs_status ON jobs (status, queued_at);
CREATE INDEX IF NOT EXISTS jobs_machine ON jobs (machine_id, status);
CREATE TABLE IF NOT EXISTS steps (
  job_id TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
  idx INTEGER NOT NULL,
  name TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending',
  exit_code INTEGER,
  started_at INTEGER,
  finished_at INTEGER,
  PRIMARY KEY (job_id, idx)
);
CREATE TABLE IF NOT EXISTS machines (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  kind TEXT NOT NULL,
  labels TEXT NOT NULL DEFAULT '[]',
  auto_labels TEXT NOT NULL DEFAULT '[]',
  token_hash TEXT NOT NULL DEFAULT '',
  os TEXT NOT NULL DEFAULT '',
  arch TEXT NOT NULL DEFAULT '',
  hostname TEXT NOT NULL DEFAULT '',
  version TEXT NOT NULL DEFAULT '',
  concurrency INTEGER NOT NULL DEFAULT 1,
  paused INTEGER NOT NULL DEFAULT 0,
  ssh_host TEXT NOT NULL DEFAULT '',
  ssh_port INTEGER NOT NULL DEFAULT 22,
  ssh_user TEXT NOT NULL DEFAULT '',
  ssh_key BLOB,
  ssh_host_key TEXT NOT NULL DEFAULT '',
  last_seen_at INTEGER,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS machines_token ON machines (token_hash);
CREATE TABLE IF NOT EXISTS join_tokens (
  id TEXT PRIMARY KEY,
  hash TEXT NOT NULL UNIQUE,
  labels TEXT NOT NULL DEFAULT '[]',
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS api_tokens (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  hash TEXT NOT NULL UNIQUE,
  scope TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  last_used_at INTEGER
);
`

func (s *Store) migrate() error {
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	// Columns added after the first release. CREATE TABLE IF NOT EXISTS leaves
	// existing tables alone, so add them in place.
	for _, c := range []struct{ table, col, def string }{
		{"pipelines", "webhook_secret", "BLOB"},
		{"pipelines", "report_status", "INTEGER NOT NULL DEFAULT 1"},
		{"builds", "pr_number", "INTEGER NOT NULL DEFAULT 0"},
		{"builds", "base_branch", "TEXT NOT NULL DEFAULT ''"},
		{"builds", "untrusted", "INTEGER NOT NULL DEFAULT 0"},
		{"jobs", "secrets", "TEXT NOT NULL DEFAULT '[]'"},
	} {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, c.table, c.col).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := s.db.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.col + ` ` + c.def); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---------- time & json helpers ----------

func ms(t time.Time) int64 { return t.UnixMilli() }

func msPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

func fromMs(v int64) time.Time { return time.UnixMilli(v).UTC() }

func fromNullMs(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMs(v.Int64)
	return &t
}

func fromNullInt(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	i := int(v.Int64)
	return &i
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func fromJSON[T any](s string) T {
	var v T
	_ = json.Unmarshal([]byte(s), &v)
	return v
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func now() time.Time { return time.Now().UTC() }

// ---------- pipelines ----------

const pipelineCols = `id, slug, name, repo_url, repo_token, branch, path, webhook_secret, report_status, last_sha, created_at, updated_at`

func scanPipeline(row interface{ Scan(...any) error }) (*Pipeline, error) {
	var p Pipeline
	var created, updated int64
	if err := row.Scan(&p.ID, &p.Slug, &p.Name, &p.RepoURL, &p.repoToken, &p.Branch, &p.Path, &p.webhookSecret, &p.ReportStatus, &p.LastSHA, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	p.HasToken = len(p.repoToken) > 0
	p.HasWebhook = len(p.webhookSecret) > 0
	p.CreatedAt, p.UpdatedAt = fromMs(created), fromMs(updated)
	return &p, nil
}

func (s *Store) CreatePipeline(ctx context.Context, p *Pipeline, sealedToken []byte) error {
	p.ID = secret.NewID()
	p.CreatedAt, p.UpdatedAt = now(), now()
	p.repoToken, p.HasToken = sealedToken, len(sealedToken) > 0
	_, err := s.db.ExecContext(ctx, `INSERT INTO pipelines (id, slug, name, repo_url, repo_token, branch, path, report_status, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		p.ID, p.Slug, p.Name, p.RepoURL, sealedToken, p.Branch, p.Path, p.ReportStatus, ms(p.CreatedAt), ms(p.UpdatedAt))
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

// UpdatePipeline updates settings. A nil sealedToken keeps the existing token.
func (s *Store) UpdatePipeline(ctx context.Context, p *Pipeline, sealedToken []byte, clearToken bool) error {
	p.UpdatedAt = now()
	q := `UPDATE pipelines SET name=?, repo_url=?, branch=?, path=?, report_status=?, updated_at=?`
	args := []any{p.Name, p.RepoURL, p.Branch, p.Path, p.ReportStatus, ms(p.UpdatedAt)}
	if sealedToken != nil || clearToken {
		q += `, repo_token=?`
		args = append(args, sealedToken)
	}
	q += ` WHERE id=?`
	args = append(args, p.ID)
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetPipeline finds a pipeline by id or slug.
func (s *Store) GetPipeline(ctx context.Context, idOrSlug string) (*Pipeline, error) {
	return scanPipeline(s.db.QueryRowContext(ctx, `SELECT `+pipelineCols+` FROM pipelines WHERE id=? OR slug=?`, idOrSlug, idOrSlug))
}

func (s *Store) ListPipelines(ctx context.Context) ([]*Pipeline, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pipelineCols+` FROM pipelines ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Pipeline
	for rows.Next() {
		p, err := scanPipeline(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeletePipeline(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM pipelines WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetWebhookSecret stores the sealed webhook secret (nil disables webhooks).
func (s *Store) SetWebhookSecret(ctx context.Context, id string, sealed []byte) error {
	res, err := s.db.ExecContext(ctx, `UPDATE pipelines SET webhook_secret=?, updated_at=? WHERE id=?`, sealed, ms(now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SetPipelineLastSHA(ctx context.Context, id, sha string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE pipelines SET last_sha=? WHERE id=?`, sha, id)
	return err
}

// ---------- builds & jobs ----------

// CreateBuild inserts a build and its jobs atomically, assigning the next
// build number for the pipeline.
func (s *Store) CreateBuild(ctx context.Context, b *Build) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `UPDATE pipelines SET next_number = next_number + 1 WHERE id=? RETURNING next_number - 1`, b.PipelineID).Scan(&b.Number); err != nil {
		return fmt.Errorf("next build number: %w", err)
	}
	b.ID = secret.NewID()
	b.CreatedAt = now()
	if _, err := tx.ExecContext(ctx, `INSERT INTO builds (id, pipeline_id, number, status, trigger, actor, branch, sha, message, author, yaml, error, created_at, started_at, finished_at, pr_number, base_branch, untrusted) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		b.ID, b.PipelineID, b.Number, b.Status, b.Trigger, b.Actor, b.Branch, b.SHA, b.Message, b.Author, b.YAML, b.Error, ms(b.CreatedAt), msPtr(b.StartedAt), msPtr(b.FinishedAt), b.PR, b.BaseBranch, b.Untrusted); err != nil {
		return err
	}
	for _, j := range b.Jobs {
		j.ID = secret.NewID()
		j.BuildID = b.ID
		if _, err := tx.ExecContext(ctx, `INSERT INTO jobs (id, build_id, key, name, seq, status, needs, runs_on, image, env, steps, timeout_secs, if_expr, approval, queued_at, finished_at, secrets, error) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			j.ID, j.BuildID, j.Key, j.Name, j.Seq, j.Status, toJSON(nonNil(j.Needs)), toJSON(nonNil(j.RunsOn)), j.Image, toJSON(j.Env), toJSON(j.Steps), j.TimeoutSecs, j.If, j.Approval, msPtr(j.QueuedAt), msPtr(j.FinishedAt), toJSON(nonNil(j.Secrets)), j.Error); err != nil {
			return err
		}
		for i, st := range j.Steps {
			if _, err := tx.ExecContext(ctx, `INSERT INTO steps (job_id, idx, name) VALUES (?,?,?)`, j.ID, i, st.Label()); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

const buildCols = `b.id, b.pipeline_id, p.slug, b.number, b.status, b.trigger, b.actor, b.branch, b.sha, b.message, b.author, b.yaml, b.error, b.created_at, b.started_at, b.finished_at, b.pr_number, b.base_branch, b.untrusted`

func scanBuild(row interface{ Scan(...any) error }) (*Build, error) {
	var b Build
	var created int64
	var started, finished sql.NullInt64
	if err := row.Scan(&b.ID, &b.PipelineID, &b.Pipeline, &b.Number, &b.Status, &b.Trigger, &b.Actor, &b.Branch, &b.SHA, &b.Message, &b.Author, &b.YAML, &b.Error, &created, &started, &finished, &b.PR, &b.BaseBranch, &b.Untrusted); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	b.CreatedAt = fromMs(created)
	b.StartedAt, b.FinishedAt = fromNullMs(started), fromNullMs(finished)
	return &b, nil
}

// GetBuild returns a build with its jobs and steps.
func (s *Store) GetBuild(ctx context.Context, id string) (*Build, error) {
	b, err := scanBuild(s.db.QueryRowContext(ctx, `SELECT `+buildCols+` FROM builds b JOIN pipelines p ON p.id = b.pipeline_id WHERE b.id=?`, id))
	if err != nil {
		return nil, err
	}
	b.Jobs, err = s.jobsWhere(ctx, `j.build_id=? ORDER BY j.seq`, id)
	return b, err
}

// GetBuildByNumber finds a build by pipeline (id or slug) and number.
func (s *Store) GetBuildByNumber(ctx context.Context, pipelineRef string, number int) (*Build, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT b.id FROM builds b JOIN pipelines p ON p.id=b.pipeline_id WHERE (p.id=? OR p.slug=?) AND b.number=?`, pipelineRef, pipelineRef, number).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.GetBuild(ctx, id)
}

// BuildFilter narrows ListBuilds.
type BuildFilter struct {
	PipelineID string
	Status     string // a build status, or "active" for non-terminal
	Before     int64  // created_at ms cursor (exclusive)
	Limit      int
}

// ListBuilds returns builds newest first, each with its jobs (no steps).
func (s *Store) ListBuilds(ctx context.Context, f BuildFilter) ([]*Build, error) {
	var where []string
	var args []any
	if f.PipelineID != "" {
		where = append(where, "b.pipeline_id=?")
		args = append(args, f.PipelineID)
	}
	switch f.Status {
	case "":
	case "active":
		where = append(where, "b.status IN ('queued','running','blocked')")
	default:
		where = append(where, "b.status=?")
		args = append(args, f.Status)
	}
	if f.Before > 0 {
		where = append(where, "b.created_at < ?")
		args = append(args, f.Before)
	}
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	q := `SELECT ` + buildCols + ` FROM builds b JOIN pipelines p ON p.id = b.pipeline_id`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY b.created_at DESC LIMIT ?"
	args = append(args, f.Limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	var out []*Build
	ids := []any{}
	byID := map[string]*Build{}
	for rows.Next() {
		b, err := scanBuild(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		b.YAML = ""
		b.Jobs = []*Job{}
		out = append(out, b)
		ids = append(ids, b.ID)
		byID[b.ID] = b
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return out, nil
	}
	jobs, err := s.jobsWhereNoSteps(ctx, `j.build_id IN (`+placeholders(len(ids))+`) ORDER BY j.seq`, ids...)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		byID[j.BuildID].Jobs = append(byID[j.BuildID].Jobs, j)
	}
	return out, nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func (s *Store) UpdateBuildStatus(ctx context.Context, b *Build) error {
	_, err := s.db.ExecContext(ctx, `UPDATE builds SET status=?, error=?, started_at=?, finished_at=? WHERE id=?`, b.Status, b.Error, msPtr(b.StartedAt), msPtr(b.FinishedAt), b.ID)
	return err
}

const jobCols = `j.id, j.build_id, j.key, j.name, j.seq, j.status, j.needs, j.runs_on, j.image, j.env, j.steps, j.timeout_secs, j.if_expr, j.approval, j.approved_by, j.machine_id, COALESCE(m.name, ''), j.exit_code, j.error, j.cancel_requested, j.queued_at, j.started_at, j.finished_at, j.heartbeat_at, j.secrets`

func scanJob(row interface{ Scan(...any) error }) (*Job, error) {
	var j Job
	var needs, runsOn, env, steps, secretsJSON string
	var exit, queued, started, finished, hb sql.NullInt64
	if err := row.Scan(&j.ID, &j.BuildID, &j.Key, &j.Name, &j.Seq, &j.Status, &needs, &runsOn, &j.Image, &env, &steps, &j.TimeoutSecs, &j.If, &j.Approval, &j.ApprovedBy, &j.MachineID, &j.MachineName, &exit, &j.Error, &j.Cancel, &queued, &started, &finished, &hb, &secretsJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	j.Needs = fromJSON[[]string](needs)
	j.RunsOn = fromJSON[[]string](runsOn)
	j.Env = fromJSON[map[string]string](env)
	j.Steps = fromJSON[[]pipeline.Step](steps)
	j.Secrets = fromJSON[[]string](secretsJSON)
	j.ExitCode = fromNullInt(exit)
	j.QueuedAt, j.StartedAt, j.FinishedAt, j.HeartbeatAt = fromNullMs(queued), fromNullMs(started), fromNullMs(finished), fromNullMs(hb)
	j.StepRuns = []*StepRun{}
	return &j, nil
}

func (s *Store) jobsWhereNoSteps(ctx context.Context, where string, args ...any) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs j LEFT JOIN machines m ON m.id = j.machine_id WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) jobsWhere(ctx context.Context, where string, args ...any) ([]*Job, error) {
	jobs, err := s.jobsWhereNoSteps(ctx, where, args...)
	if err != nil || len(jobs) == 0 {
		return jobs, err
	}
	ids := make([]any, len(jobs))
	byID := map[string]*Job{}
	for i, j := range jobs {
		ids[i] = j.ID
		byID[j.ID] = j
	}
	rows, err := s.db.QueryContext(ctx, `SELECT job_id, idx, name, status, exit_code, started_at, finished_at FROM steps WHERE job_id IN (`+placeholders(len(ids))+`) ORDER BY job_id, idx`, ids...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var jobID string
		var st StepRun
		var exit, started, finished sql.NullInt64
		if err := rows.Scan(&jobID, &st.Index, &st.Name, &st.Status, &exit, &started, &finished); err != nil {
			return nil, err
		}
		st.ExitCode = fromNullInt(exit)
		st.StartedAt, st.FinishedAt = fromNullMs(started), fromNullMs(finished)
		byID[jobID].StepRuns = append(byID[jobID].StepRuns, &st)
	}
	return jobs, rows.Err()
}

func (s *Store) GetJob(ctx context.Context, id string) (*Job, error) {
	jobs, err := s.jobsWhere(ctx, `j.id=?`, id)
	if err != nil {
		return nil, err
	}
	if len(jobs) == 0 {
		return nil, ErrNotFound
	}
	return jobs[0], nil
}

// SaveJobState persists the scheduler-owned fields of a job.
func (s *Store) SaveJobState(ctx context.Context, j *Job) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status=?, machine_id=?, exit_code=?, error=?, cancel_requested=?, approved_by=?, queued_at=?, started_at=?, finished_at=?, heartbeat_at=? WHERE id=?`,
		j.Status, j.MachineID, intPtr(j.ExitCode), j.Error, j.Cancel, j.ApprovedBy, msPtr(j.QueuedAt), msPtr(j.StartedAt), msPtr(j.FinishedAt), msPtr(j.HeartbeatAt), j.ID)
	return err
}

func intPtr(i *int) any {
	if i == nil {
		return nil
	}
	return *i
}

// FinishPendingSteps marks steps that never ran with a final status.
func (s *Store) FinishPendingSteps(ctx context.Context, jobID, status string) error {
	t := ms(now())
	if _, err := s.db.ExecContext(ctx, `UPDATE steps SET status=?, finished_at=? WHERE job_id=? AND status='running'`, status, t, jobID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE steps SET status='skipped' WHERE job_id=? AND status='pending'`, jobID)
	return err
}

// SetStep records a step transition reported by a machine.
func (s *Store) SetStep(ctx context.Context, jobID string, idx int, status string, exitCode *int) error {
	t := ms(now())
	var err error
	if status == "running" {
		_, err = s.db.ExecContext(ctx, `UPDATE steps SET status=?, started_at=? WHERE job_id=? AND idx=?`, status, t, jobID, idx)
	} else {
		_, err = s.db.ExecContext(ctx, `UPDATE steps SET status=?, exit_code=?, finished_at=? WHERE job_id=? AND idx=?`, status, intPtr(exitCode), t, jobID, idx)
	}
	return err
}

// Lease atomically assigns the oldest queued job whose runs-on labels the
// machine satisfies. Returns ErrNotFound when nothing is eligible.
func (s *Store) Lease(ctx context.Context, m *Machine) (*Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id, runs_on FROM jobs WHERE status='queued' ORDER BY queued_at, seq LIMIT 500`)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, l := range m.AllLabels() {
		have[l] = true
	}
	var pick string
	for rows.Next() {
		var id, runsOn string
		if err := rows.Scan(&id, &runsOn); err != nil {
			rows.Close()
			return nil, err
		}
		if LabelsMatch(fromJSON[[]string](runsOn), have) {
			pick = id
			break
		}
	}
	rows.Close()
	if pick == "" {
		return nil, ErrNotFound
	}
	t := ms(now())
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET status='running', machine_id=?, started_at=?, heartbeat_at=? WHERE id=? AND status='queued'`, m.ID, t, t, pick)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetJob(ctx, pick)
}

// LabelsMatch reports whether every wanted label is in have.
func LabelsMatch(want []string, have map[string]bool) bool {
	for _, w := range want {
		if !have[w] {
			return false
		}
	}
	return true
}

func (s *Store) Heartbeat(ctx context.Context, jobID string) (cancel bool, err error) {
	err = s.db.QueryRowContext(ctx, `UPDATE jobs SET heartbeat_at=? WHERE id=? RETURNING cancel_requested`, ms(now()), jobID).Scan(&cancel)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	return cancel, err
}

// StaleJobs returns running jobs whose machine stopped heart-beating.
func (s *Store) StaleJobs(ctx context.Context, olderThan time.Time) ([]*Job, error) {
	return s.jobsWhereNoSteps(ctx, `j.status='running' AND (j.heartbeat_at IS NULL OR j.heartbeat_at < ?)`, ms(olderThan))
}

// ActiveBuildIDs returns builds that are not finished.
func (s *Store) ActiveBuildIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM builds WHERE status IN ('queued','running','blocked')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// QueuedJobs returns all jobs waiting for a machine (for the UI and matching hints).
func (s *Store) QueuedJobs(ctx context.Context) ([]*Job, error) {
	return s.jobsWhereNoSteps(ctx, `j.status='queued' ORDER BY j.queued_at`)
}

// RunningJobsByMachine maps machine IDs to the jobs they are running.
func (s *Store) RunningJobsByMachine(ctx context.Context) (map[string][]RunningRef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT j.machine_id, j.id, j.name, b.id, p.slug, b.number FROM jobs j JOIN builds b ON b.id=j.build_id JOIN pipelines p ON p.id=b.pipeline_id WHERE j.status='running'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]RunningRef{}
	for rows.Next() {
		var mid string
		var r RunningRef
		if err := rows.Scan(&mid, &r.JobID, &r.JobName, &r.BuildID, &r.Pipeline, &r.Number); err != nil {
			return nil, err
		}
		out[mid] = append(out[mid], r)
	}
	return out, rows.Err()
}

// CountRunning returns how many jobs a machine is running.
func (s *Store) CountRunning(ctx context.Context, machineID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE machine_id=? AND status='running'`, machineID).Scan(&n)
	return n, err
}

// ---------- machines ----------

const machineCols = `id, name, kind, labels, auto_labels, os, arch, hostname, version, concurrency, paused, ssh_host, ssh_port, ssh_user, ssh_key, ssh_host_key, last_seen_at, created_at`

func scanMachine(row interface{ Scan(...any) error }) (*Machine, error) {
	var m Machine
	var labels, auto string
	var seen sql.NullInt64
	var created int64
	if err := row.Scan(&m.ID, &m.Name, &m.Kind, &labels, &auto, &m.OS, &m.Arch, &m.Hostname, &m.Version, &m.Concurrency, &m.Paused, &m.SSHHost, &m.SSHPort, &m.SSHUser, &m.sshKey, &m.SSHHostKey, &seen, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	m.Labels = fromJSON[[]string](labels)
	m.AutoLabels = fromJSON[[]string](auto)
	if m.Labels == nil {
		m.Labels = []string{}
	}
	if m.AutoLabels == nil {
		m.AutoLabels = []string{}
	}
	m.LastSeenAt = fromNullMs(seen)
	m.CreatedAt = fromMs(created)
	m.RunningJobs = []RunningRef{}
	return &m, nil
}

// CreateMachine inserts a machine. tokenHash is set for agents; sealedKey for SSH.
func (s *Store) CreateMachine(ctx context.Context, m *Machine, tokenHash string, sealedKey []byte) error {
	m.ID = secret.NewID()
	m.CreatedAt = now()
	if m.Concurrency <= 0 {
		m.Concurrency = 1
	}
	m.sshKey = sealedKey
	_, err := s.db.ExecContext(ctx, `INSERT INTO machines (id, name, kind, labels, auto_labels, token_hash, os, arch, hostname, version, concurrency, ssh_host, ssh_port, ssh_user, ssh_key, ssh_host_key, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.Name, m.Kind, toJSON(nonNil(m.Labels)), toJSON(nonNil(m.AutoLabels)), tokenHash, m.OS, m.Arch, m.Hostname, m.Version, m.Concurrency, m.SSHHost, m.SSHPort, m.SSHUser, sealedKey, m.SSHHostKey, ms(m.CreatedAt))
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

func (s *Store) GetMachine(ctx context.Context, idOrName string) (*Machine, error) {
	return scanMachine(s.db.QueryRowContext(ctx, `SELECT `+machineCols+` FROM machines WHERE id=? OR name=?`, idOrName, idOrName))
}

func (s *Store) MachineByToken(ctx context.Context, token string) (*Machine, error) {
	return scanMachine(s.db.QueryRowContext(ctx, `SELECT `+machineCols+` FROM machines WHERE kind='agent' AND token_hash=?`, secret.Hash(token)))
}

func (s *Store) ListMachines(ctx context.Context) ([]*Machine, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+machineCols+` FROM machines ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Machine
	for rows.Next() {
		m, err := scanMachine(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// UpdateMachineSettings changes user-editable fields.
func (s *Store) UpdateMachineSettings(ctx context.Context, m *Machine) error {
	res, err := s.db.ExecContext(ctx, `UPDATE machines SET name=?, labels=?, concurrency=?, paused=? WHERE id=?`, m.Name, toJSON(nonNil(m.Labels)), m.Concurrency, m.Paused, m.ID)
	if isUnique(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchMachine records that a machine checked in, with its self-reported facts.
func (s *Store) TouchMachine(ctx context.Context, m *Machine) error {
	t := now()
	m.LastSeenAt = &t
	_, err := s.db.ExecContext(ctx, `UPDATE machines SET os=?, arch=?, hostname=?, version=?, auto_labels=?, last_seen_at=? WHERE id=?`, m.OS, m.Arch, m.Hostname, m.Version, toJSON(nonNil(m.AutoLabels)), ms(t), m.ID)
	return err
}

func (s *Store) DeleteMachine(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM machines WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- join tokens ----------

func (s *Store) CreateJoinToken(ctx context.Context, labels []string, ttl time.Duration) (string, *JoinToken, error) {
	tok := secret.NewToken(secret.PrefixJoin)
	jt := &JoinToken{ID: secret.NewID(), Labels: nonNil(labels), CreatedAt: now(), ExpiresAt: now().Add(ttl)}
	_, err := s.db.ExecContext(ctx, `INSERT INTO join_tokens (id, hash, labels, created_at, expires_at) VALUES (?,?,?,?,?)`, jt.ID, secret.Hash(tok), toJSON(jt.Labels), ms(jt.CreatedAt), ms(jt.ExpiresAt))
	return tok, jt, err
}

// LookupJoinToken returns a valid (unexpired) join token.
func (s *Store) LookupJoinToken(ctx context.Context, tok string) (*JoinToken, error) {
	var jt JoinToken
	var labels string
	var created, expires int64
	err := s.db.QueryRowContext(ctx, `SELECT id, labels, created_at, expires_at FROM join_tokens WHERE hash=? AND expires_at > ?`, secret.Hash(tok), ms(now())).Scan(&jt.ID, &labels, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	jt.Labels = fromJSON[[]string](labels)
	jt.CreatedAt, jt.ExpiresAt = fromMs(created), fromMs(expires)
	return &jt, nil
}

func (s *Store) ListJoinTokens(ctx context.Context) ([]*JoinToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, labels, created_at, expires_at FROM join_tokens WHERE expires_at > ? ORDER BY created_at DESC`, ms(now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*JoinToken
	for rows.Next() {
		var jt JoinToken
		var labels string
		var c, e int64
		if err := rows.Scan(&jt.ID, &labels, &c, &e); err != nil {
			return nil, err
		}
		jt.Labels = fromJSON[[]string](labels)
		jt.CreatedAt, jt.ExpiresAt = fromMs(c), fromMs(e)
		out = append(out, &jt)
	}
	return out, rows.Err()
}

func (s *Store) DeleteJoinToken(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM join_tokens WHERE id=?`, id)
	return err
}

// ---------- API tokens ----------

func (s *Store) CreateAPIToken(ctx context.Context, name, scope string) (string, *APIToken, error) {
	tok := secret.NewToken(secret.PrefixAPI)
	t := &APIToken{ID: secret.NewID(), Name: name, Scope: scope, CreatedAt: now()}
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens (id, name, hash, scope, created_at) VALUES (?,?,?,?,?)`, t.ID, name, secret.Hash(tok), scope, ms(t.CreatedAt))
	return tok, t, err
}

// LookupAPIToken resolves a token and records its use.
func (s *Store) LookupAPIToken(ctx context.Context, tok string) (*APIToken, error) {
	var t APIToken
	var created int64
	var used sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT id, name, scope, created_at, last_used_at FROM api_tokens WHERE hash=?`, secret.Hash(tok)).Scan(&t.ID, &t.Name, &t.Scope, &created, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.CreatedAt, t.LastUsedAt = fromMs(created), fromNullMs(used)
	// Coarse write: at most once a minute per token.
	if t.LastUsedAt == nil || time.Since(*t.LastUsedAt) > time.Minute {
		_, _ = s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at=? WHERE id=?`, ms(now()), t.ID)
	}
	return &t, nil
}

func (s *Store) ListAPITokens(ctx context.Context) ([]*APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, scope, created_at, last_used_at FROM api_tokens ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*APIToken
	for rows.Next() {
		var t APIToken
		var c int64
		var u sql.NullInt64
		if err := rows.Scan(&t.ID, &t.Name, &t.Scope, &c, &u); err != nil {
			return nil, err
		}
		t.CreatedAt, t.LastUsedAt = fromMs(c), fromNullMs(u)
		out = append(out, &t)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAPIToken(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountBuildsByStatus feeds /metrics.
func (s *Store) CountBuildsByStatus(ctx context.Context) (map[string]int, error) {
	return s.countBy(ctx, `SELECT status, COUNT(*) FROM builds GROUP BY status`)
}

// CountJobsByStatus feeds /metrics.
func (s *Store) CountJobsByStatus(ctx context.Context) (map[string]int, error) {
	return s.countBy(ctx, `SELECT status, COUNT(*) FROM jobs GROUP BY status`)
}

func (s *Store) countBy(ctx context.Context, q string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

func (s *Store) CountAdminTokens(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE scope='admin'`).Scan(&n)
	return n, err
}

// ---------- pipeline secrets ----------

// SetSecret creates or replaces a sealed secret value.
func (s *Store) SetSecret(ctx context.Context, pipelineID, name string, sealed []byte, by string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO pipeline_secrets (pipeline_id, name, value, updated_at, updated_by) VALUES (?,?,?,?,?)
ON CONFLICT (pipeline_id, name) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at, updated_by=excluded.updated_by`,
		pipelineID, name, sealed, ms(now()), by)
	return err
}

func (s *Store) DeleteSecret(ctx context.Context, pipelineID, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM pipeline_secrets WHERE pipeline_id=? AND name=?`, pipelineID, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListSecrets returns names and metadata, never values.
func (s *Store) ListSecrets(ctx context.Context, pipelineID string) ([]Secret, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, updated_at, updated_by FROM pipeline_secrets WHERE pipeline_id=? ORDER BY name`, pipelineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Secret{}
	for rows.Next() {
		var sec Secret
		var at int64
		if err := rows.Scan(&sec.Name, &at, &sec.UpdatedBy); err != nil {
			return nil, err
		}
		sec.UpdatedAt = fromMs(at)
		out = append(out, sec)
	}
	return out, rows.Err()
}

// SealedSecrets returns the sealed values for the named secrets. Missing
// names are simply absent from the map.
func (s *Store) SealedSecrets(ctx context.Context, pipelineID string, names []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	if len(names) == 0 {
		return out, nil
	}
	args := []any{pipelineID}
	for _, n := range names {
		args = append(args, n)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name, value FROM pipeline_secrets WHERE pipeline_id=? AND name IN (`+placeholders(len(names))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		var v []byte
		if err := rows.Scan(&n, &v); err != nil {
			return nil, err
		}
		out[n] = v
	}
	return out, rows.Err()
}

// FindBuild returns the newest build of a pipeline for a commit and trigger,
// used to ignore repeated pull-request events for the same head commit.
func (s *Store) FindBuild(ctx context.Context, pipelineID, sha, trigger string) (*Build, error) {
	return scanBuild(s.db.QueryRowContext(ctx, `SELECT `+buildCols+` FROM builds b JOIN pipelines p ON p.id = b.pipeline_id WHERE b.pipeline_id=? AND b.sha=? AND b.trigger=? ORDER BY b.number DESC LIMIT 1`, pipelineID, sha, trigger))
}

// ActivePRBuilds returns unfinished builds of a pull request, newest first.
func (s *Store) ActivePRBuilds(ctx context.Context, pipelineID string, pr int) ([]*Build, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+buildCols+` FROM builds b JOIN pipelines p ON p.id = b.pipeline_id
WHERE b.pipeline_id=? AND b.pr_number=? AND b.status NOT IN ('success','failed','cancelled') ORDER BY b.number DESC`, pipelineID, pr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Build
	for rows.Next() {
		b, err := scanBuild(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

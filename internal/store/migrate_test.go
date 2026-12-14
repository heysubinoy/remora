package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// A database created before webhooks existed gains the new columns in place
// and keeps its rows; new rows default to reporting statuses.
func TestMigrateAddsColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE pipelines (
  id TEXT PRIMARY KEY, slug TEXT NOT NULL UNIQUE, name TEXT NOT NULL, repo_url TEXT NOT NULL,
  repo_token BLOB, branch TEXT NOT NULL DEFAULT 'main', path TEXT NOT NULL DEFAULT 'remora.yml',
  last_sha TEXT NOT NULL DEFAULT '', next_number INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
INSERT INTO pipelines (id, slug, name, repo_url, created_at, updated_at) VALUES ('p1', 'old', 'Old', '/srv/old', 1, 1);`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	p, err := s.GetPipeline(context.Background(), "old")
	if err != nil {
		t.Fatal(err)
	}
	if !p.ReportStatus || p.HasWebhook {
		t.Fatalf("migrated pipeline: %+v", p)
	}
	if err := s.SetWebhookSecret(context.Background(), p.ID, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	if p, _ = s.GetPipeline(context.Background(), "old"); !p.HasWebhook {
		t.Fatal("webhook secret not stored")
	}
	// Opening again is a no-op.
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
}

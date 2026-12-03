package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrationFromV1ToLatest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mail.db")
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1 + `PRAGMA user_version = 1;
		INSERT INTO messages (gmail_id, thread_id, internal_date, body_html, first_synced_at, last_synced_at, state_changed_at)
		VALUES ('m1', 't1', 1, '<img src="cid:Logo@X">', 1, 1, 1);
		INSERT INTO attachments (gmail_id, part_id, filename, mime_type, size, content_id, is_inline) VALUES
		('m1', '1', 'a.pdf', 'application/pdf', 10, '', 0),
		('m1', '2', 'logo.png', 'image/png', 10, 'logo@x', 0),
		('m1', '3', 'x.pdf', 'application/pdf', 10, 'p@x', 1);`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var v int
	s.db.QueryRow("PRAGMA user_version").Scan(&v)
	if v != len(migrations) {
		t.Fatalf("user_version %d, want %d", v, len(migrations))
	}
	rows, _ := s.db.Query(`SELECT name FROM pragma_table_info('attachments')`)
	var cols []string
	for rows.Next() {
		var c string
		rows.Scan(&c)
		cols = append(cols, c)
	}
	rows.Close()
	if got := strings.Join(cols, ","); strings.Contains(got, "stored_path") || strings.Contains(got, "fetch_state") || !strings.Contains(got, "hidden") {
		t.Fatalf("columns after migration: %s", got)
	}
	var hiddenPart string
	if err := s.db.QueryRow(`SELECT part_id FROM attachments WHERE gmail_id = 'm1' AND hidden = 1`).Scan(&hiddenPart); err != nil || hiddenPart != "2" {
		t.Fatalf("hidden after migration: %q %v", hiddenPart, err)
	}
}

func TestMigrationFromV2KeepsActionsAndAllowsMultiService(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mail.db")
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1 + schemaV2 + `PRAGMA user_version = 2;
		INSERT INTO actions (id, type, status, payload, idempotency_key, attempts, max_attempts, not_before, result, created_at, updated_at, finished_at)
		VALUES ('act_old', 'send', 'done', '{"to":["a@x.org"],"subject":"s","body":"b"}', 'k1', 1, 5, 1, '{"messageId":"m1","threadId":"t1"}', 1, 2, 2);`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	old, err := s.GetAction(ctx, "act_old")
	if err != nil || old.Status != "done" || old.Service != "gmail" || old.IdempotencyKey != "k1" || string(old.Result) != `{"messageId":"m1","threadId":"t1"}` {
		t.Fatalf("existing action after migration: %+v %v", old, err)
	}
	if _, _, err := s.CreateAction(ctx, "gmail", "draft", json.RawMessage(`{"body":"x"}`), "k1", 5, 10, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("reused idempotency key: %v", err)
	}
	// Multi-service actions (e.g. drive, docs) are accepted in v5 without altering schema.
	a, created, err := s.CreateAction(ctx, "drive", "drive.create_folder", json.RawMessage(`{"name":"Notes"}`), "", 5, 10, 0)
	if err != nil || !created || a.Service != "drive" || a.Type != "drive.create_folder" {
		t.Fatalf("create drive action: %+v %v %v", a, created, err)
	}
	// Empty type is still rejected.
	if _, err := s.db.Exec(`INSERT INTO actions (id, service, type, status, payload, max_attempts, not_before, created_at, updated_at)
		VALUES ('bad', 'gmail', '', 'pending', '{}', 1, 1, 1, 1)`); err == nil {
		t.Fatal("empty action type accepted")
	}
	var idx int
	s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name IN ('actions_queue', 'actions_created', 'actions_service')`).Scan(&idx)
	if idx != 3 {
		t.Fatalf("indexes after migration: %d", idx)
	}
}

func TestMigrationFromV3AndPerServiceMigrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mail.db")
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1 + schemaV2 + schemaV3 + `PRAGMA user_version = 3;
		INSERT INTO actions (id, type, status, payload, idempotency_key, attempts, max_attempts, not_before, created_at, updated_at)
		VALUES ('act_v3', 'draft_reply', 'pending', '{"messageId":"m1","body":"b"}', 'k3', 0, 5, 1, 1, 1);`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if a, err := s.GetAction(ctx, "act_v3"); err != nil || a.Type != "draft_reply" || a.Service != "gmail" || a.IdempotencyKey != "k3" {
		t.Fatalf("action after migration: %+v %v", a, err)
	}

	// Independent per-service schema migration (e.g. for a future Drive service).
	driveMigrations := []string{
		`CREATE TABLE drive_files (file_id TEXT PRIMARY KEY, name TEXT NOT NULL);`,
		`ALTER TABLE drive_files ADD COLUMN mime_type TEXT NOT NULL DEFAULT '';`,
	}
	if err := s.MigrateService(ctx, "drive", driveMigrations[:1]); err != nil {
		t.Fatal(err)
	}
	// Running again at v2 upgrades only v1 -> v2.
	if err := s.MigrateService(ctx, "drive", driveMigrations); err != nil {
		t.Fatal(err)
	}
	// Idempotent re-run at v2.
	if err := s.MigrateService(ctx, "drive", driveMigrations); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO drive_files(file_id, name, mime_type) VALUES ('f1', 'Doc', 'application/vnd.google-apps.document')`); err != nil {
		t.Fatalf("drive_files insert: %v", err)
	}
}

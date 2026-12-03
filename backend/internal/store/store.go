// Package store owns the SQLite database, core schema migrations, key-value
// metadata, per-service schema migrations, and the generic outbound action queue.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
)

var (
	ErrNotFound   = errors.New("not found")
	ErrConflict   = errors.New("conflict")
	ErrStaleClaim = errors.New("stale claim")
	ErrBadQuery   = errors.New("bad query")
)

// Store owns the SQLite database. Nothing is cached in memory: every query goes
// to SQLite, whose page cache is capped per connection.
type Store struct {
	db   *sql.DB
	path string

	hooksMu sync.RWMutex
	hooks   map[string]ActionHook
}

const driverName = "sqlite3_gws_mcp"

var registerDriver sync.Once

// connectionPragmas run on every new connection. cache_size is negative KiB, so
// each connection keeps at most 2 MiB of pages; the pool holds at most 4.
var connectionPragmas = []string{
	"PRAGMA journal_mode = WAL",
	"PRAGMA synchronous = NORMAL",
	"PRAGMA foreign_keys = ON",
	"PRAGMA busy_timeout = 5000",
	"PRAGMA cache_size = -2000",
	"PRAGMA journal_size_limit = 67108864",
	"PRAGMA temp_store = FILE",
}

func Open(path string) (*Store, error) {
	registerDriver.Do(func() {
		sql.Register(driverName, &sqlite3.SQLiteDriver{
			ConnectHook: func(c *sqlite3.SQLiteConn) error {
				for _, p := range connectionPragmas {
					if _, err := c.Exec(p, nil); err != nil {
						return fmt.Errorf("%s: %w", p, err)
					}
				}
				return nil
			},
		})
	})
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	// _txlock=immediate: every write transaction takes the write lock up front, so
	// concurrent writers queue on busy_timeout instead of failing on lock upgrade.
	db, err := sql.Open(driverName, "file:"+path+"?_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(2 * time.Minute)

	s := &Store{db: db, path: path, hooks: map[string]ActionHook{}}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) DB() *sql.DB  { return s.db }
func (s *Store) Path() string { return s.path }

func (s *Store) Close() error {
	// Let SQLite refresh its query planner statistics before exit; cheap when idle.
	_, _ = s.db.Exec("PRAGMA optimize")
	return s.db.Close()
}

func (s *Store) Ping(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

// Backup writes a consistent, compacted snapshot with VACUUM INTO. It is safe to
// run while the service is writing (WAL readers see a stable snapshot).
func (s *Store) Backup(ctx context.Context, dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("%s already exists", dest)
	}
	if strings.ContainsRune(dest, 0) {
		return errors.New("invalid destination")
	}
	_, err := s.db.ExecContext(ctx, "VACUUM INTO ?", dest)
	return err
}

// migrations[i] upgrades the core schema from user_version i to i+1.
// v1..v4 match the original school-email-sync database so existing mail.db files
// upgrade in place without data loss; v5 generalizes the actions queue and adds
// per-service migration tracking for additional Google Workspace services.
var migrations = []string{schemaV1, schemaV2, schemaV3, schemaV4, schemaV5}

func (s *Store) migrate(ctx context.Context) error {
	var v int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this binary supports (%d)", v, len(migrations))
	}
	for i := v; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("schema v%d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// MigrateService runs independent, versioned migrations for a Google Workspace
// service module (e.g. "drive", "docs", "slides"). Each entry in stmts upgrades
// the service from version i to i+1 inside a single transaction.
func (s *Store) MigrateService(ctx context.Context, service string, stmts []string) error {
	var cur int
	err := s.db.QueryRowContext(ctx, `SELECT version FROM service_migrations WHERE service = ?`, service).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		cur = 0
	} else if err != nil {
		return err
	}
	if cur > len(stmts) {
		return fmt.Errorf("service %q schema version %d is newer than this binary supports (%d)", service, cur, len(stmts))
	}
	for i := cur; i < len(stmts); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, stmts[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("service %s schema v%d: %w", service, i+1, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO service_migrations(service, version, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(service) DO UPDATE SET version = excluded.version, updated_at = excluded.updated_at`,
			service, i+1, time.Now().UnixMilli()); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// All timestamps are Unix milliseconds.
const schemaV1 = `
CREATE TABLE messages (
  gmail_id            TEXT PRIMARY KEY,
  thread_id           TEXT NOT NULL,
  history_id          TEXT NOT NULL DEFAULT '',
  rfc822_message_id   TEXT NOT NULL DEFAULT '',
  in_reply_to         TEXT NOT NULL DEFAULT '',
  references_hdr      TEXT NOT NULL DEFAULT '',
  from_addr           TEXT NOT NULL DEFAULT '',
  to_addrs            TEXT NOT NULL DEFAULT '',
  cc_addrs            TEXT NOT NULL DEFAULT '',
  bcc_addrs           TEXT NOT NULL DEFAULT '',
  reply_to            TEXT NOT NULL DEFAULT '',
  subject             TEXT NOT NULL DEFAULT '',
  date_header         TEXT NOT NULL DEFAULT '',
  internal_date       INTEGER NOT NULL,
  snippet             TEXT NOT NULL DEFAULT '',
  size_estimate       INTEGER NOT NULL DEFAULT 0,
  body_text           TEXT,
  body_text_truncated INTEGER NOT NULL DEFAULT 0,
  body_text_derived   INTEGER NOT NULL DEFAULT 0,
  body_html           TEXT,
  body_html_truncated INTEGER NOT NULL DEFAULT 0,
  label_ids           TEXT NOT NULL DEFAULT '[]',
  is_unread           INTEGER NOT NULL DEFAULT 0,
  is_starred          INTEGER NOT NULL DEFAULT 0,
  is_important        INTEGER NOT NULL DEFAULT 0,
  in_inbox            INTEGER NOT NULL DEFAULT 0,
  in_sent             INTEGER NOT NULL DEFAULT 0,
  in_trash            INTEGER NOT NULL DEFAULT 0,
  in_spam             INTEGER NOT NULL DEFAULT 0,
  is_draft            INTEGER NOT NULL DEFAULT 0,
  gmail_deleted       INTEGER NOT NULL DEFAULT 0,
  first_synced_at     INTEGER NOT NULL,
  last_synced_at      INTEGER NOT NULL,
  state_changed_at    INTEGER NOT NULL
);
CREATE INDEX messages_by_date   ON messages(internal_date DESC, gmail_id DESC);
CREATE INDEX messages_by_thread ON messages(thread_id, internal_date);
CREATE INDEX messages_unread    ON messages(internal_date DESC) WHERE is_unread = 1;

CREATE TABLE attachments (
  id                  INTEGER PRIMARY KEY,
  gmail_id            TEXT NOT NULL REFERENCES messages(gmail_id) ON DELETE CASCADE,
  part_id             TEXT NOT NULL,
  filename            TEXT NOT NULL DEFAULT '',
  mime_type           TEXT NOT NULL DEFAULT '',
  size                INTEGER NOT NULL DEFAULT 0,
  gmail_attachment_id TEXT NOT NULL DEFAULT '',
  content_id          TEXT NOT NULL DEFAULT '',
  is_inline           INTEGER NOT NULL DEFAULT 0,
  fetch_state         TEXT NOT NULL DEFAULT 'none'
                      CHECK (fetch_state IN ('none', 'requested', 'stored', 'failed')),
  stored_path         TEXT,
  sha256              TEXT,
  fetched_at          INTEGER,
  UNIQUE (gmail_id, part_id)
);

CREATE VIRTUAL TABLE messages_fts USING fts5(
  subject, from_addr, to_addrs, cc_addrs, body_text,
  content = 'messages', content_rowid = 'rowid',
  tokenize = 'unicode61 remove_diacritics 2'
);
CREATE TRIGGER messages_fts_ai AFTER INSERT ON messages BEGIN
  INSERT INTO messages_fts(rowid, subject, from_addr, to_addrs, cc_addrs, body_text)
  VALUES (new.rowid, new.subject, new.from_addr, new.to_addrs, new.cc_addrs, new.body_text);
END;
CREATE TRIGGER messages_fts_ad AFTER DELETE ON messages BEGIN
  INSERT INTO messages_fts(messages_fts, rowid, subject, from_addr, to_addrs, cc_addrs, body_text)
  VALUES ('delete', old.rowid, old.subject, old.from_addr, old.to_addrs, old.cc_addrs, old.body_text);
END;
CREATE TRIGGER messages_fts_au AFTER UPDATE OF subject, from_addr, to_addrs, cc_addrs, body_text ON messages BEGIN
  INSERT INTO messages_fts(messages_fts, rowid, subject, from_addr, to_addrs, cc_addrs, body_text)
  VALUES ('delete', old.rowid, old.subject, old.from_addr, old.to_addrs, old.cc_addrs, old.body_text);
  INSERT INTO messages_fts(rowid, subject, from_addr, to_addrs, cc_addrs, body_text)
  VALUES (new.rowid, new.subject, new.from_addr, new.to_addrs, new.cc_addrs, new.body_text);
END;

CREATE TABLE labels (
  label_id   TEXT PRIMARY KEY,
  name       TEXT NOT NULL,
  type       TEXT NOT NULL DEFAULT 'user',
  updated_at INTEGER NOT NULL
);

CREATE TABLE actions (
  id              TEXT PRIMARY KEY,
  type            TEXT NOT NULL CHECK (type IN ('send', 'reply')),
  status          TEXT NOT NULL CHECK (status IN ('pending', 'claimed', 'done', 'failed', 'cancelled')),
  payload         TEXT NOT NULL,
  idempotency_key TEXT UNIQUE,
  attempts        INTEGER NOT NULL DEFAULT 0,
  max_attempts    INTEGER NOT NULL,
  claim_id        TEXT,
  lease_until     INTEGER,
  not_before      INTEGER NOT NULL,
  last_error      TEXT,
  result          TEXT,
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  finished_at     INTEGER
);
CREATE INDEX actions_queue   ON actions(status, not_before, created_at);
CREATE INDEX actions_created ON actions(created_at DESC);

CREATE TABLE kv (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);
`

const schemaV2 = `
ALTER TABLE attachments DROP COLUMN fetch_state;
ALTER TABLE attachments DROP COLUMN stored_path;
ALTER TABLE attachments DROP COLUMN sha256;
ALTER TABLE attachments DROP COLUMN fetched_at;
ALTER TABLE attachments ADD COLUMN hidden INTEGER NOT NULL DEFAULT 0;
UPDATE attachments SET hidden = ` + AttachmentHiddenSQL + `;
`

const schemaV3 = `
CREATE TABLE actions_v3 (
  id              TEXT PRIMARY KEY,
  type            TEXT NOT NULL CHECK (type IN ('send', 'reply', 'draft', 'draft_reply')),
  status          TEXT NOT NULL CHECK (status IN ('pending', 'claimed', 'done', 'failed', 'cancelled')),
  payload         TEXT NOT NULL,
  idempotency_key TEXT UNIQUE,
  attempts        INTEGER NOT NULL DEFAULT 0,
  max_attempts    INTEGER NOT NULL,
  claim_id        TEXT,
  lease_until     INTEGER,
  not_before      INTEGER NOT NULL,
  last_error      TEXT,
  result          TEXT,
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  finished_at     INTEGER
);
INSERT INTO actions_v3 (rowid, id, type, status, payload, idempotency_key, attempts, max_attempts, claim_id,
  lease_until, not_before, last_error, result, created_at, updated_at, finished_at)
SELECT rowid, id, type, status, payload, idempotency_key, attempts, max_attempts, claim_id,
  lease_until, not_before, last_error, result, created_at, updated_at, finished_at FROM actions;
DROP TABLE actions;
ALTER TABLE actions_v3 RENAME TO actions;
CREATE INDEX actions_queue   ON actions(status, not_before, created_at);
CREATE INDEX actions_created ON actions(created_at DESC);
`

const schemaV4 = `
CREATE TABLE actions_v4 (
  id              TEXT PRIMARY KEY,
  type            TEXT NOT NULL CHECK (type IN ('send', 'reply', 'draft', 'draft_reply', 'forward', 'draft_forward',
                                                'modify', 'draft_update', 'draft_delete', 'draft_send')),
  status          TEXT NOT NULL CHECK (status IN ('pending', 'claimed', 'done', 'failed', 'cancelled')),
  payload         TEXT NOT NULL,
  idempotency_key TEXT UNIQUE,
  attempts        INTEGER NOT NULL DEFAULT 0,
  max_attempts    INTEGER NOT NULL,
  claim_id        TEXT,
  lease_until     INTEGER,
  not_before      INTEGER NOT NULL,
  last_error      TEXT,
  result          TEXT,
  local_undo      TEXT,
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  finished_at     INTEGER
);
INSERT INTO actions_v4 (rowid, id, type, status, payload, idempotency_key, attempts, max_attempts, claim_id,
  lease_until, not_before, last_error, result, created_at, updated_at, finished_at)
SELECT rowid, id, type, status, payload, idempotency_key, attempts, max_attempts, claim_id,
  lease_until, not_before, last_error, result, created_at, updated_at, finished_at FROM actions;
DROP TABLE actions;
ALTER TABLE actions_v4 RENAME TO actions;
CREATE INDEX actions_queue   ON actions(status, not_before, created_at);
CREATE INDEX actions_created ON actions(created_at DESC);

CREATE TABLE drafts (
  draft_id            TEXT PRIMARY KEY,
  message_id          TEXT NOT NULL,
  thread_id           TEXT NOT NULL DEFAULT '',
  has_content         INTEGER NOT NULL DEFAULT 0,
  to_addrs            TEXT NOT NULL DEFAULT '',
  cc_addrs            TEXT NOT NULL DEFAULT '',
  bcc_addrs           TEXT NOT NULL DEFAULT '',
  subject             TEXT NOT NULL DEFAULT '',
  in_reply_to         TEXT NOT NULL DEFAULT '',
  internal_date       INTEGER NOT NULL DEFAULT 0,
  body_text           TEXT,
  body_text_truncated INTEGER NOT NULL DEFAULT 0,
  body_text_derived   INTEGER NOT NULL DEFAULT 0,
  attachments         TEXT NOT NULL DEFAULT '[]',
  synced_at           INTEGER NOT NULL
);
CREATE INDEX drafts_by_date ON drafts(internal_date DESC);
`

// schemaV5 generalizes the actions table so any Google Workspace service (Gmail,
// Drive, Docs, Slides, Calendar, ...) can queue actions without altering the
// CHECK constraint, and introduces service_migrations for independent per-service
// schemas.
const schemaV5 = `
CREATE TABLE actions_v5 (
  id              TEXT PRIMARY KEY,
  service         TEXT NOT NULL DEFAULT 'gmail',
  type            TEXT NOT NULL CHECK (length(type) > 0),
  status          TEXT NOT NULL CHECK (status IN ('pending', 'claimed', 'done', 'failed', 'cancelled')),
  payload         TEXT NOT NULL,
  idempotency_key TEXT UNIQUE,
  attempts        INTEGER NOT NULL DEFAULT 0,
  max_attempts    INTEGER NOT NULL,
  claim_id        TEXT,
  lease_until     INTEGER,
  not_before      INTEGER NOT NULL,
  last_error      TEXT,
  result          TEXT,
  local_undo      TEXT,
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  finished_at     INTEGER
);
INSERT INTO actions_v5 (rowid, id, service, type, status, payload, idempotency_key, attempts, max_attempts, claim_id,
  lease_until, not_before, last_error, result, local_undo, created_at, updated_at, finished_at)
SELECT rowid, id, 'gmail', type, status, payload, idempotency_key, attempts, max_attempts, claim_id,
  lease_until, not_before, last_error, result, local_undo, created_at, updated_at, finished_at FROM actions;
DROP TABLE actions;
ALTER TABLE actions_v5 RENAME TO actions;
CREATE INDEX actions_queue   ON actions(status, not_before, created_at);
CREATE INDEX actions_created ON actions(created_at DESC);
CREATE INDEX actions_service ON actions(service, created_at DESC);

CREATE TABLE service_migrations (
  service    TEXT PRIMARY KEY,
  version    INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
`

// AttachmentHiddenSQL decides whether an attachments row is part of the message
// body rather than a file the sender attached.
const AttachmentHiddenSQL = `CASE
  WHEN mime_type IN ('application/pkcs7-signature', 'application/x-pkcs7-signature', 'application/pgp-signature') THEN 1
  WHEN mime_type NOT LIKE 'image/%' OR content_id = '' THEN 0
  WHEN is_inline = 1 THEN 1
  WHEN instr(lower(coalesce((SELECT body_html FROM messages m WHERE m.gmail_id = attachments.gmail_id), '')),
             'cid:' || lower(content_id)) > 0 THEN 1
  ELSE 0 END`

func (s *Store) SetKV(ctx context.Context, key, value string, now int64) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO kv(key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, now)
	return err
}

func SetKVTx(ctx context.Context, tx *sql.Tx, key, value string, now int64) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO kv(key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, now)
	return err
}

func (s *Store) GetKVTime(ctx context.Context, key string) (int64, error) {
	var t int64
	err := s.db.QueryRowContext(ctx, `SELECT updated_at FROM kv WHERE key = ?`, key).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return t, err
}

// Querier matches *sql.DB and *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func QueryStrings(ctx context.Context, q Querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func MsToRFC3339(ms int64) string {
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func RandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

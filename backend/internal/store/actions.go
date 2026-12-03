package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Outbound actions are queued here and executed by Google Apps Script, which is
// the only component holding Google credentials. Lifecycle:
//
//	pending -> claimed (poll) -> done (complete)
//	                          -> pending again with backoff (retryable failure)
//	                          -> failed (permanent failure or attempts exhausted)
//	pending -> cancelled (local client)
//
// A claim is a lease. If Apps Script never reports, the lease expires and the
// action becomes pending again; Apps Script keeps its own journal so it never
// performs non-idempotent actions twice.

const maxErrorText = 2000

// ActionHook lets a service apply optimistic local state changes when an action
// is queued and revert them if the action is cancelled or finally fails.
type ActionHook struct {
	OnCreate func(ctx context.Context, tx *sql.Tx, payload json.RawMessage, now int64) (undo string, err error)
	OnRevert func(ctx context.Context, tx *sql.Tx, actionID, undo string, payload json.RawMessage, now int64) error
}

// RegisterActionHook binds optional create/revert transaction hooks to an action type.
func (s *Store) RegisterActionHook(actionType string, hook ActionHook) {
	s.hooksMu.Lock()
	defer s.hooksMu.Unlock()
	s.hooks[actionType] = hook
}

func (s *Store) actionHook(actionType string) (ActionHook, bool) {
	s.hooksMu.RLock()
	defer s.hooksMu.RUnlock()
	h, ok := s.hooks[actionType]
	return h, ok
}

type Action struct {
	ID             string          `json:"id"`
	Service        string          `json:"service,omitempty"`
	Type           string          `json:"type"`
	Status         string          `json:"status"`
	Payload        json.RawMessage `json:"payload"`
	IdempotencyKey string          `json:"idempotencyKey,omitempty"`
	Attempts       int             `json:"attempts"`
	MaxAttempts    int             `json:"maxAttempts"`
	NotBefore      string          `json:"notBefore"`
	LeaseUntil     string          `json:"leaseUntil,omitempty"`
	LastError      string          `json:"lastError,omitempty"`
	Result         json.RawMessage `json:"result,omitempty"`
	CreatedAt      string          `json:"createdAt"`
	UpdatedAt      string          `json:"updatedAt"`
	FinishedAt     string          `json:"finishedAt,omitempty"`
}

type ClaimedAction struct {
	ID         string          `json:"id"`
	Service    string          `json:"service,omitempty"`
	Type       string          `json:"type"`
	ClaimID    string          `json:"claimId"`
	Attempt    int             `json:"attempt"`
	LeaseUntil string          `json:"leaseUntil"`
	Payload    json.RawMessage `json:"payload"`
}

// retryDelay is 30s, 1m, 2m, 4m ... capped at 30 minutes.
func retryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 7 {
		return 30 * time.Minute
	}
	d := 30 * time.Second << (attempt - 1)
	return min(d, 30*time.Minute)
}

const actionColumns = `id, service, type, status, payload, coalesce(idempotency_key, ''), attempts, max_attempts, not_before,
	lease_until, coalesce(last_error, ''), result, created_at, updated_at, finished_at`

func scanAction(sc interface{ Scan(...any) error }) (*Action, error) {
	var a Action
	var payload string
	var result sql.NullString
	var notBefore, created, updated int64
	var lease, finished sql.NullInt64
	if err := sc.Scan(&a.ID, &a.Service, &a.Type, &a.Status, &payload, &a.IdempotencyKey, &a.Attempts, &a.MaxAttempts,
		&notBefore, &lease, &a.LastError, &result, &created, &updated, &finished); err != nil {
		return nil, err
	}
	a.Payload = json.RawMessage(payload)
	if result.Valid {
		a.Result = json.RawMessage(result.String)
	}
	a.NotBefore, a.CreatedAt, a.UpdatedAt = MsToRFC3339(notBefore), MsToRFC3339(created), MsToRFC3339(updated)
	if lease.Valid {
		a.LeaseUntil = MsToRFC3339(lease.Int64)
	}
	if finished.Valid {
		a.FinishedAt = MsToRFC3339(finished.Int64)
	}
	return &a, nil
}

func getActionTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (*Action, error) {
	a, err := scanAction(q.QueryRowContext(ctx, `SELECT `+actionColumns+` FROM actions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

func (s *Store) GetAction(ctx context.Context, id string) (*Action, error) {
	return getActionTx(ctx, s.db, id)
}

func (s *Store) revertActionTx(ctx context.Context, tx *sql.Tx, actionID string, now int64) error {
	var typ, payload string
	var undo sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT type, local_undo, payload FROM actions WHERE id = ?`, actionID).
		Scan(&typ, &undo, &payload)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !undo.Valid) {
		return nil
	}
	if err != nil {
		return err
	}
	if hook, ok := s.actionHook(typ); ok && hook.OnRevert != nil {
		if err := hook.OnRevert(ctx, tx, actionID, undo.String, json.RawMessage(payload), now); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE actions SET local_undo = NULL WHERE id = ?`, actionID)
	return err
}

// CreateAction queues an action that Apps Script may perform from notBefore on
// (0 = immediately). With an idempotency key, repeating the same request returns
// the original action (created=false); reusing the key for a different request is
// a conflict.
func (s *Store) CreateAction(ctx context.Context, service, typ string, payload json.RawMessage, idemKey string, maxAttempts int, now, notBefore int64) (*Action, bool, error) {
	if service == "" {
		service = "gmail"
	}
	if notBefore < now {
		notBefore = now
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()

	if idemKey != "" {
		var id, existingType, existingPayload string
		err := tx.QueryRowContext(ctx, `SELECT id, type, payload FROM actions WHERE idempotency_key = ?`, idemKey).
			Scan(&id, &existingType, &existingPayload)
		if err == nil {
			if existingType != typ || existingPayload != string(payload) {
				return nil, false, fmt.Errorf("%w: idempotencyKey was already used for a different action (%s)", ErrConflict, id)
			}
			a, err := getActionTx(ctx, tx, id)
			return a, false, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, false, err
		}
	}

	id := "act_" + RandomHex(10)
	var key any
	if idemKey != "" {
		key = idemKey
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO actions
		(id, service, type, status, payload, idempotency_key, attempts, max_attempts, not_before, created_at, updated_at)
		VALUES (?, ?, ?, 'pending', ?, ?, 0, ?, ?, ?, ?)`,
		id, service, typ, string(payload), key, maxAttempts, notBefore, now, now); err != nil {
		return nil, false, err
	}
	if hook, ok := s.actionHook(typ); ok && hook.OnCreate != nil {
		undo, err := hook.OnCreate(ctx, tx, payload, now)
		if err != nil {
			return nil, false, err
		}
		if undo != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE actions SET local_undo = ? WHERE id = ?`, undo, id); err != nil {
				return nil, false, err
			}
		}
	}
	a, err := getActionTx(ctx, tx, id)
	if err != nil {
		return nil, false, err
	}
	return a, true, tx.Commit()
}

// FindRecentAction returns the newest action with exactly this type and payload
// created at or after since that has not been cancelled or failed, or nil.
func (s *Store) FindRecentAction(ctx context.Context, typ string, payload json.RawMessage, since int64) (*Action, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM actions WHERE type = ? AND payload = ? AND created_at >= ?
		AND status NOT IN ('cancelled', 'failed') ORDER BY created_at DESC LIMIT 1`, typ, string(payload), since).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.GetAction(ctx, id)
}

// ClaimActions returns up to limit ready actions and leases them to the caller.
// Expired leases are recovered first.
func (s *Store) ClaimActions(ctx context.Context, limit int, now int64, lease time.Duration) ([]ClaimedAction, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `UPDATE actions SET status = 'pending', claim_id = NULL, lease_until = NULL,
		not_before = ?, updated_at = ?, last_error = 'lease expired without a report'
		WHERE status = 'claimed' AND lease_until < ? AND attempts < max_attempts`, now, now, now); err != nil {
		return nil, err
	}
	expired, err := QueryStrings(ctx, tx, `SELECT id FROM actions
		WHERE status = 'claimed' AND lease_until < ? AND attempts >= max_attempts AND local_undo IS NOT NULL`, now)
	if err != nil {
		return nil, err
	}
	for _, id := range expired {
		if err := s.revertActionTx(ctx, tx, id, now); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE actions SET status = 'failed', claim_id = NULL, lease_until = NULL,
		updated_at = ?, finished_at = ?, last_error = 'lease expired on the final attempt; outcome unknown'
		WHERE status = 'claimed' AND lease_until < ? AND attempts >= max_attempts`, now, now, now); err != nil {
		return nil, err
	}

	rows, err := tx.QueryContext(ctx, `SELECT id FROM actions WHERE status = 'pending' AND not_before <= ?
		ORDER BY created_at, rowid LIMIT ?`, now, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	leaseUntil := now + lease.Milliseconds()
	out := make([]ClaimedAction, 0, len(ids))
	for _, id := range ids {
		claim := RandomHex(16)
		if _, err := tx.ExecContext(ctx, `UPDATE actions SET status = 'claimed', attempts = attempts + 1, claim_id = ?,
			lease_until = ?, updated_at = ? WHERE id = ?`, claim, leaseUntil, now, id); err != nil {
			return nil, err
		}
		var c ClaimedAction
		var payload string
		if err := tx.QueryRowContext(ctx, `SELECT id, service, type, attempts, payload FROM actions WHERE id = ?`, id).
			Scan(&c.ID, &c.Service, &c.Type, &c.Attempt, &payload); err != nil {
			return nil, err
		}
		c.ClaimID, c.LeaseUntil, c.Payload = claim, MsToRFC3339(leaseUntil), json.RawMessage(payload)
		out = append(out, c)
	}
	if err := SetKVTx(ctx, tx, "last_poll", fmt.Sprint(len(out)), now); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// CompleteAction records success. A completion is a fact, so it is accepted
// whatever the current lease, and repeating it is harmless.
func (s *Store) CompleteAction(ctx context.Context, id string, result json.RawMessage, now int64) (*Action, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	a, err := getActionTx(ctx, tx, id)
	if err != nil {
		return nil, false, err
	}
	if a.Status == "done" {
		return a, true, nil
	}
	if len(result) == 0 {
		result = json.RawMessage("{}")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE actions SET status = 'done', result = ?, claim_id = NULL, lease_until = NULL,
		local_undo = NULL, updated_at = ?, finished_at = ? WHERE id = ?`, string(result), now, now, id); err != nil {
		return nil, false, err
	}
	a, err = getActionTx(ctx, tx, id)
	if err != nil {
		return nil, false, err
	}
	return a, false, tx.Commit()
}

// FailAction records a failed attempt by the current claim holder. Retryable
// failures go back to pending with exponential backoff until max_attempts.
func (s *Store) FailAction(ctx context.Context, id, claimID, msg string, retryable bool, now int64) (*Action, error) {
	if len(msg) > maxErrorText {
		msg = truncateUTF8(msg, maxErrorText)
	}
	msg = strings.ToValidUTF8(msg, "?")
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var status string
	var claim sql.NullString
	var attempts, maxAttempts int
	err = tx.QueryRowContext(ctx, `SELECT status, claim_id, attempts, max_attempts FROM actions WHERE id = ?`, id).
		Scan(&status, &claim, &attempts, &maxAttempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != "claimed" || !claim.Valid || claim.String != claimID {
		return nil, fmt.Errorf("%w: action is %s and this claim is no longer current", ErrStaleClaim, status)
	}
	if retryable && attempts < maxAttempts {
		notBefore := now + retryDelay(attempts).Milliseconds()
		_, err = tx.ExecContext(ctx, `UPDATE actions SET status = 'pending', claim_id = NULL, lease_until = NULL,
			not_before = ?, last_error = ?, updated_at = ? WHERE id = ?`, notBefore, msg, now, id)
	} else {
		if retryable {
			msg = "giving up after " + fmt.Sprint(attempts) + " attempts: " + msg
		}
		if err := s.revertActionTx(ctx, tx, id, now); err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE actions SET status = 'failed', claim_id = NULL, lease_until = NULL,
			last_error = ?, updated_at = ?, finished_at = ? WHERE id = ?`, msg, now, now, id)
	}
	if err != nil {
		return nil, err
	}
	a, err := getActionTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return a, tx.Commit()
}

// CancelAction withdraws an action that Apps Script has not picked up yet.
func (s *Store) CancelAction(ctx context.Context, id string, now int64) (*Action, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	a, err := getActionTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if a.Status != "pending" {
		return a, fmt.Errorf("%w: only pending actions can be cancelled (status is %s)", ErrConflict, a.Status)
	}
	if err := s.revertActionTx(ctx, tx, id, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE actions SET status = 'cancelled', updated_at = ?, finished_at = ? WHERE id = ?`, now, now, id); err != nil {
		return nil, err
	}
	a, err = getActionTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return a, tx.Commit()
}

func (s *Store) ListActions(ctx context.Context, status string, limit int) ([]*Action, error) {
	return s.ListServiceActions(ctx, "", status, limit)
}

// ListServiceActions lists queued actions, optionally filtered by service and/or status.
func (s *Store) ListServiceActions(ctx context.Context, service, status string, limit int) ([]*Action, error) {
	q := `SELECT ` + actionColumns + ` FROM actions`
	var where []string
	var args []any
	if service != "" {
		where = append(where, `service = ?`)
		args = append(args, service)
	}
	if status != "" {
		where = append(where, `status = ?`)
		args = append(args, status)
	}
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	q += ` ORDER BY created_at DESC, rowid DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Action{}
	for rows.Next() {
		a, err := scanAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListActiveActionsByTypes returns pending or claimed actions whose type is in types,
// ordered oldest first.
func (s *Store) ListActiveActionsByTypes(ctx context.Context, types ...string) ([]*Action, error) {
	if len(types) == 0 {
		return nil, nil
	}
	ph := strings.Repeat("?,", len(types))
	ph = ph[:len(ph)-1]
	args := make([]any, len(types))
	for i, t := range types {
		args[i] = t
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+actionColumns+` FROM actions WHERE status IN ('pending', 'claimed') AND type IN (`+ph+`) ORDER BY created_at`,
		args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Action{}
	for rows.Next() {
		a, err := scanAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

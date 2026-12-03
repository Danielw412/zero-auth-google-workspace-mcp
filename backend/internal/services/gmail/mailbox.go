package gmail

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/store"
)

func modifiedLabels(labels []string, p ActionPayload) []string {
	set := make(map[string]bool, len(labels)+len(p.AddLabelIDs)+1)
	for _, l := range labels {
		set[l] = true
	}
	for _, l := range p.RemoveLabelIDs {
		delete(set, l)
	}
	for _, l := range p.AddLabelIDs {
		set[l] = true
	}
	if p.Trash {
		set["TRASH"] = true
	}
	if p.Untrash {
		delete(set, "TRASH")
	}
	out := make([]string, 0, len(set))
	for l := range set {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

func modifyTargets(ctx context.Context, q store.Querier, p ActionPayload) ([]string, error) {
	ids := append([]string{}, p.MessageIDs...)
	for _, t := range p.ThreadIDs {
		more, err := store.QueryStrings(ctx, q, `SELECT gmail_id FROM messages WHERE thread_id = ?`, t)
		if err != nil {
			return nil, err
		}
		ids = append(ids, more...)
	}
	return dedupe(ids), nil
}

func setMessageLabels(ctx context.Context, tx *sql.Tx, id string, labels []string, now int64) error {
	f := flagsFor(labels)
	_, err := tx.ExecContext(ctx, `UPDATE messages SET
		label_ids = ?, is_unread = ?, is_starred = ?, is_important = ?, in_inbox = ?, in_sent = ?,
		in_trash = ?, in_spam = ?, is_draft = ?, state_changed_at = ?
		WHERE gmail_id = ?`,
		canonicalLabels(labels), f.unread, f.starred, f.important, f.inbox, f.sent, f.trash, f.spam, f.draft, now, id)
	return err
}

func applyLocalModify(ctx context.Context, tx *sql.Tx, p ActionPayload, now int64) (string, error) {
	ids, err := modifyTargets(ctx, tx, p)
	if err != nil {
		return "", err
	}
	undo := map[string][]string{}
	for _, id := range ids {
		var labels string
		err := tx.QueryRowContext(ctx, `SELECT label_ids FROM messages WHERE gmail_id = ? AND gmail_deleted = 0`, id).Scan(&labels)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		old := decodeLabels(labels)
		next := modifiedLabels(old, p)
		if canonicalLabels(next) == labels {
			continue
		}
		if err := setMessageLabels(ctx, tx, id, next, now); err != nil {
			return "", err
		}
		undo[id] = old
	}
	if len(undo) == 0 {
		return "", nil
	}
	b, err := json.Marshal(undo)
	return string(b), err
}

func revertLocalModify(ctx context.Context, tx *sql.Tx, undo string, payload json.RawMessage, now int64) error {
	var prior map[string][]string
	var p ActionPayload
	if json.Unmarshal([]byte(undo), &prior) != nil || json.Unmarshal(payload, &p) != nil {
		return nil
	}
	for id, old := range prior {
		var cur string
		err := tx.QueryRowContext(ctx, `SELECT label_ids FROM messages WHERE gmail_id = ?`, id).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if cur != canonicalLabels(modifiedLabels(old, p)) {
			continue
		}
		if err := setMessageLabels(ctx, tx, id, old, now); err != nil {
			return err
		}
	}
	return nil
}

type LabelInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Messages int64  `json:"messages"`
	Unread   int64  `json:"unread"`
}

func (s *Service) ListLabels(ctx context.Context) ([]LabelInfo, error) {
	rows, err := s.db().QueryContext(ctx, `SELECT l.label_id, l.name, l.type, coalesce(c.n, 0), coalesce(c.u, 0)
		FROM labels l LEFT JOIN (
			SELECT j.value AS id, count(*) AS n, sum(m.is_unread) AS u
			FROM messages m, json_each(m.label_ids) j
			WHERE m.in_trash = 0 AND m.in_spam = 0 AND m.gmail_deleted = 0
			GROUP BY j.value) c ON c.id = l.label_id
		ORDER BY l.type DESC, l.name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LabelInfo{}
	for rows.Next() {
		var l LabelInfo
		if err := rows.Scan(&l.ID, &l.Name, &l.Type, &l.Messages, &l.Unread); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

var systemLabelNames = map[string]string{
	"inbox": "INBOX", "unread": "UNREAD", "starred": "STARRED", "important": "IMPORTANT",
	"sent": "SENT", "draft": "DRAFT", "drafts": "DRAFT", "spam": "SPAM", "trash": "TRASH", "chat": "CHAT",
	"personal": "CATEGORY_PERSONAL", "social": "CATEGORY_SOCIAL", "promotions": "CATEGORY_PROMOTIONS",
	"updates": "CATEGORY_UPDATES", "forums": "CATEGORY_FORUMS",
	"category:personal": "CATEGORY_PERSONAL", "category:social": "CATEGORY_SOCIAL",
	"category:promotions": "CATEGORY_PROMOTIONS", "category:updates": "CATEGORY_UPDATES", "category:forums": "CATEGORY_FORUMS",
}

func (s *Service) ResolveLabel(ctx context.Context, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	var id string
	err := s.db().QueryRowContext(ctx, `SELECT label_id FROM labels WHERE label_id = ?
		UNION ALL SELECT label_id FROM labels WHERE name = ? COLLATE NOCASE
		UNION ALL SELECT label_id FROM labels WHERE replace(name, ' ', '-') = ? COLLATE NOCASE
		LIMIT 1`, name, name, name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if sys, ok := systemLabelNames[strings.ToLower(name)]; ok {
		return sys, nil
	}
	if up := strings.ToUpper(name); strings.HasPrefix(up, "CATEGORY_") || slices.Contains(systemLabelIDs, up) {
		return up, nil
	}
	return "", nil
}

var systemLabelIDs = []string{"INBOX", "UNREAD", "STARRED", "IMPORTANT", "SENT", "DRAFT", "SPAM", "TRASH", "CHAT"}

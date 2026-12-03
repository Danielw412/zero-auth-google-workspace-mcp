// Package gmail implements the Gmail Google Workspace service module:
// SQLite mailbox storage & FTS5 search, Apps Script sync/client HTTP endpoints,
// outbound mail/draft/label actions, on-demand attachment conversion, and MCP tools.
package gmail

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/bridge"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/config"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/convert"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/server"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/store"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

const gmailInstructions = `Gmail (synced to this private server about once a minute):
- Read and search mail, send, forward and schedule mail, manage drafts, and organize the mailbox (read/unread, star, archive, labels, trash).
- Only use send_email, reply_to_email, forward_email or send_draft when the user has asked you to send in this conversation. Show the recipients, subject, full text and any attachments first and get the user's confirmation.
- Sending is queued: mail goes out through Gmail about one to two minutes later (or at send_at when scheduled) and can be stopped with cancel_email until then.
- When the user wants to review or send an email themselves, or asks you to draft one, use create_draft: it saves the email in their Gmail Drafts folder and sends nothing. Only create, edit or delete drafts the user asked for.
- Only change emails with update_emails (mark read, archive, label, trash, ...) when the user asked for that change, and say which emails will change first.
- Searching: search_emails accepts Gmail-style queries (from:, to:, subject:, label:, is:unread, has:attachment, filename:, in:sent, after:2026/10/01, newer_than:7d, "exact phrase", a OR b, and exclusions such as -from:noreply -label:newsletters -word). Results are newest first. Use get_email or get_thread to read full text, list_labels for label names, and mailbox_status to check how fresh the data is.
- Attachments: search_emails, get_email and get_thread list each email's attachments with an attachment_id. get_attachment downloads one from Gmail when needed and returns its text (PDF, Word, text, CSV) or image. The same message_id and attachment_id can be attached to an email being sent, replied, forwarded or drafted.
- Drafts: list_drafts and get_draft show the Gmail Drafts folder; update_draft, send_draft and delete_draft change it.`

// Service implements server.Service for Gmail.
type Service struct {
	cfg       config.Config
	store     *store.Store
	log       *slog.Logger
	now       func() time.Time
	fetcher   bridge.AttachmentFetcher
	conv      *convert.Converter
	attachSem chan struct{}
	kit       ws.Kit // live Gmail REST calls (filters, labels, vacation) through Apps Script

	accountMu sync.Mutex
	account   string // mailbox owner's address, once known
}

func New(d server.Deps) *Service {
	return &Service{
		cfg:       d.Cfg,
		store:     d.Store,
		log:       d.Log,
		now:       d.Now,
		fetcher:   d.AttachmentFetcher,
		conv:      d.Converter,
		attachSem: d.AttachSem,
		kit:       ws.NewKit(d),
	}
}

func (s *Service) Name() string { return "gmail" }

// SetFetcher overrides the attachment fetcher (used in tests).
func (s *Service) SetFetcher(f bridge.AttachmentFetcher) { s.fetcher = f }

func (s *Service) nowMS() int64 { return s.now().UnixMilli() }

func (s *Service) db() *sql.DB { return s.store.DB() }

func (s *Service) RegisterStore(_ context.Context, st *store.Store) error {
	// Gmail's core tables (messages, attachments, messages_fts, labels, drafts)
	// are managed in store's core v1..v4 migrations for backward compatibility
	// with existing mail.db files. Register the optimistic local-modify hook here.
	st.RegisterActionHook("modify", store.ActionHook{
		OnCreate: func(ctx context.Context, tx *sql.Tx, payload json.RawMessage, now int64) (string, error) {
			var p ActionPayload
			if err := json.Unmarshal(payload, &p); err != nil {
				return "", err
			}
			return applyLocalModify(ctx, tx, p, now)
		},
		OnRevert: func(ctx context.Context, tx *sql.Tx, actionID, undo string, payload json.RawMessage, now int64) error {
			return revertLocalModify(ctx, tx, undo, payload, now)
		},
	})
	return nil
}

func (s *Service) RegisterRoutes(r server.RouteRegistrar) {
	// Apps Script sync endpoints (SYNC_SECRET).
	r.HandleSync("POST /v1/sync/messages", server.MaxIngestBody, s.handleIngestBatch(r))
	r.HandleSync("POST /v1/sync/message", server.MaxIngestBody, s.handleIngestOne(r))
	r.HandleSync("POST /v1/sync/known", server.MaxListBody, s.handleKnown(r))
	r.HandleSync("POST /v1/sync/state", server.MaxListBody, s.handleState(r))
	r.HandleSync("POST /v1/sync/labels", server.MaxListBody, s.handleLabels(r))
	r.HandleSync("POST /v1/sync/drafts", server.MaxIngestBody, s.handleDrafts(r))
	r.HandleSync("POST /v1/sync/attachments", server.MaxIngestBody, s.handleAttachmentMetadata(r))

	// Local client endpoints (API_SECRET).
	r.HandleClient("GET /v1/messages", 0, s.handleSearch(r))
	r.HandleClient("GET /v1/messages/{id}", 0, s.handleGetMessage(r))
	r.HandleClient("GET /v1/threads/{id}", 0, s.handleGetThread(r))
	r.HandleClient("GET /v1/stats", 0, s.handleStats(r))
}

func (s *Service) RegisterActions(r server.ActionRegistrar) {
	h := gmailActionHandler{}
	for _, typ := range gmailActionTypes {
		r.RegisterAction(typ, h)
	}
}

func (s *Service) RegisterMCP(reg *mcp.Registry) {
	reg.AddTools(s.mcpTools()...)
	reg.AddResourceProvider(&attachmentResourceProvider{svc: s})
	reg.AddInstructions(gmailInstructions)
	s.kit.Register(reg, s.settingsTools())
	reg.AddInstructions(settingsInstructions)
}

func (s *Service) accountEmail(ctx context.Context) string {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	if s.account == "" {
		if me, err := s.AccountEmail(ctx); err == nil {
			s.account = me
		}
	}
	return s.account
}

func (s *Service) gmailURL(ctx context.Context, threadID string) string {
	if me := s.accountEmail(ctx); me != "" {
		return "https://mail.google.com/mail/u/" + url.PathEscape(me) + "/#all/" + threadID
	}
	return "https://mail.google.com/mail/#all/" + threadID
}

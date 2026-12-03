package gmail

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/convert"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/server"
)

const (
	maxRecipients        = 50
	maxActionSubject     = 500
	maxActionBody        = 1 << 20
	maxActionHTMLBody    = 2 << 20
	maxIdemKey           = 200
	maxModifyTargets     = 100      // emails plus conversations in one modify action
	maxOutgoingFiles     = 10       // attachments on one outgoing email
	maxOutgoingFileBytes = 20 << 20 // their total size (Gmail's limit is 25 MB per email, encoded)
)

// gmailActionTypes lists all action types registered by the Gmail service in display order.
var gmailActionTypes = []string{
	"send", "reply", "forward", "draft", "draft_reply", "draft_forward",
	"modify", "draft_update", "draft_delete", "draft_send",
}

type ActionRequest struct {
	Type           string          `json:"type"`
	To             []string        `json:"to"`
	Cc             []string        `json:"cc"`
	Bcc            []string        `json:"bcc"`
	Subject        string          `json:"subject"`
	Body           string          `json:"body"`
	HTMLBody       string          `json:"htmlBody"`
	MessageID      string          `json:"messageId"`
	ThreadID       string          `json:"threadId"`
	ReplyAll       bool            `json:"replyAll"`
	IdempotencyKey string          `json:"idempotencyKey"`
	SendAt         string          `json:"sendAt"`
	Attachments    []AttachmentRef `json:"attachments"`
	// modify
	MessageIDs     []string `json:"messageIds"`
	ThreadIDs      []string `json:"threadIds"`
	AddLabelIDs    []string `json:"addLabelIds"`
	RemoveLabelIDs []string `json:"removeLabelIds"`
	Trash          bool     `json:"trash"`
	Untrash        bool     `json:"untrash"`
	// draft_update, draft_delete, draft_send
	DraftID         string `json:"draftId"`
	DraftMessageID  string `json:"draftMessageId"`
	DropAttachments bool   `json:"dropAttachments"`
}

// AttachmentRef names a file attached to a synced email (attachmentId is Gmail's
// MIME part ID or "#<position>").
type AttachmentRef struct {
	MessageID    string `json:"messageId"`
	AttachmentID string `json:"attachmentId"`
	Filename     string `json:"filename,omitempty"`
	Size         int64  `json:"size,omitempty"`
}

// ActionPayload is what Apps Script receives. Field names match Gmail.gs.
type ActionPayload struct {
	To          []string        `json:"to,omitempty"`
	Cc          []string        `json:"cc,omitempty"`
	Bcc         []string        `json:"bcc,omitempty"`
	Subject     string          `json:"subject,omitempty"`
	Body        string          `json:"body"`
	HTMLBody    string          `json:"htmlBody,omitempty"`
	MessageID   string          `json:"messageId,omitempty"`
	ThreadID    string          `json:"threadId,omitempty"`
	ReplyAll    bool            `json:"replyAll,omitempty"`
	Attachments []AttachmentRef `json:"attachments,omitempty"`

	MessageIDs     []string `json:"messageIds,omitempty"`
	ThreadIDs      []string `json:"threadIds,omitempty"`
	AddLabelIDs    []string `json:"addLabelIds,omitempty"`
	RemoveLabelIDs []string `json:"removeLabelIds,omitempty"`
	Trash          bool     `json:"trash,omitempty"`
	Untrash        bool     `json:"untrash,omitempty"`

	DraftID         string `json:"draftId,omitempty"`
	DraftMessageID  string `json:"draftMessageId,omitempty"`
	DropAttachments bool   `json:"dropAttachments,omitempty"`
}

type ActionResult struct {
	MessageID string   `json:"messageId,omitempty"`
	ThreadID  string   `json:"threadId,omitempty"`
	DraftID   string   `json:"draftId,omitempty"`
	Modified  int      `json:"modified,omitempty"`
	Missing   []string `json:"missing,omitempty"`
}

func isDraftAction(typ string) bool {
	return typ == "draft" || typ == "draft_reply" || typ == "draft_forward" || typ == "draft_update"
}

func sendsMail(typ string) bool {
	return typ == "send" || typ == "reply" || typ == "forward" || typ == "draft_send"
}

var actionFields = map[string]string{
	"send":          "to cc bcc subject body htmlBody attachments",
	"draft":         "to cc bcc subject body htmlBody attachments",
	"reply":         "messageId threadId replyAll cc bcc body htmlBody attachments",
	"draft_reply":   "messageId threadId replyAll cc bcc body htmlBody attachments",
	"forward":       "messageId to cc bcc body attachments",
	"draft_forward": "messageId to cc bcc body attachments",
	"modify":        "messageIds threadIds addLabelIds removeLabelIds trash untrash",
	"draft_update":  "draftId draftMessageId to cc bcc subject body htmlBody attachments dropAttachments",
	"draft_delete":  "draftId draftMessageId",
	"draft_send":    "draftId draftMessageId",
}

const actionTypeNames = `"send", "reply", "forward", "draft", "draft_reply", "draft_forward", "modify", "draft_update", "draft_delete" or "draft_send"`

var labelsNotModifiable = map[string]bool{"SENT": true, "DRAFT": true, "CHAT": true, "TRASH": true, "SPAM": true}

var attachmentRefPattern = regexp.MustCompile(`^(#[0-9]{1,3}|[0-9A-Za-z.]{1,64})$`)

type gmailActionHandler struct{}

func (gmailActionHandler) Parse(raw json.RawMessage) (server.ParsedAction, error) {
	var req ActionRequest
	if err := server.DecodeJSON(bytes.NewReader(raw), &req); err != nil {
		return server.ParsedAction{}, err
	}
	payload, err := req.toPayload()
	if err != nil {
		return server.ParsedAction{}, err
	}
	sendAt, err := parseSendAt(req.SendAt)
	if err != nil {
		return server.ParsedAction{}, err
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return server.ParsedAction{}, err
	}
	return server.ParsedAction{
		Service:        "gmail",
		Type:           req.Type,
		Payload:        payloadBytes,
		IdempotencyKey: req.IdempotencyKey,
		NotBefore:      sendAt,
	}, nil
}

func (gmailActionHandler) ValidateResult(raw json.RawMessage) error {
	var res ActionResult
	if err := server.DecodeJSON(bytes.NewReader(raw), &res); err != nil {
		return err
	}
	for _, id := range append([]string{res.MessageID, res.ThreadID, res.DraftID}, res.Missing...) {
		if id != "" && !gmailIDPattern.MatchString(id) {
			return errors.New("result: invalid Gmail id")
		}
	}
	if len(res.Missing) > maxModifyTargets || res.Modified < 0 {
		return errors.New("result: invalid modify counts")
	}
	return nil
}

func validateAddressList(field string, list []string) error {
	for i, a := range list {
		if a == "" || len(a) > 320 || strings.ContainsAny(a, "\r\n\x00,;") {
			return fmt.Errorf("%s[%d]: must be a single email address (no commas, semicolons or line breaks)", field, i)
		}
		addr, err := mail.ParseAddress(a)
		if err != nil || !strings.Contains(addr.Address, "@") {
			return fmt.Errorf("%s[%d]: invalid email address", field, i)
		}
	}
	return nil
}

func hasControl(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

func (r *ActionRequest) setFields() []string {
	var out []string
	add := func(name string, set bool) {
		if set {
			out = append(out, name)
		}
	}
	add("to", len(r.To) > 0)
	add("cc", len(r.Cc) > 0)
	add("bcc", len(r.Bcc) > 0)
	add("subject", r.Subject != "")
	add("body", r.Body != "")
	add("htmlBody", r.HTMLBody != "")
	add("messageId", r.MessageID != "")
	add("threadId", r.ThreadID != "")
	add("replyAll", r.ReplyAll)
	add("attachments", len(r.Attachments) > 0)
	add("messageIds", len(r.MessageIDs) > 0)
	add("threadIds", len(r.ThreadIDs) > 0)
	add("addLabelIds", len(r.AddLabelIDs) > 0)
	add("removeLabelIds", len(r.RemoveLabelIDs) > 0)
	add("trash", r.Trash)
	add("untrash", r.Untrash)
	add("draftId", r.DraftID != "")
	add("draftMessageId", r.DraftMessageID != "")
	add("dropAttachments", r.DropAttachments)
	return out
}

func validateIDs(field string, ids []string, pattern *regexp.Regexp) error {
	for i, id := range ids {
		if !pattern.MatchString(id) {
			return fmt.Errorf("%s[%d]: invalid id %q", field, i, truncateForError(id))
		}
	}
	return nil
}

func dedupe(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func validateAttachmentRefs(refs []AttachmentRef) error {
	if len(refs) > maxOutgoingFiles {
		return fmt.Errorf("attachments: at most %d files", maxOutgoingFiles)
	}
	seen := map[string]bool{}
	for i, a := range refs {
		if !gmailIDPattern.MatchString(a.MessageID) {
			return fmt.Errorf("attachments[%d].messageId: invalid Gmail message id", i)
		}
		if a.AttachmentID == "" || len(a.AttachmentID) > 65 || !attachmentRefPattern.MatchString(a.AttachmentID) {
			return fmt.Errorf("attachments[%d].attachmentId: invalid", i)
		}
		key := a.MessageID + "/" + a.AttachmentID
		if seen[key] {
			return fmt.Errorf("attachments[%d]: listed twice", i)
		}
		seen[key] = true
		if len(a.Filename) > maxAttachmentName || hasControl(a.Filename) || a.Size < 0 {
			return fmt.Errorf("attachments[%d]: invalid filename or size", i)
		}
	}
	return nil
}

func parseSendAt(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0, errors.New("sendAt: use RFC 3339, e.g. 2026-11-24T07:30:00-05:00")
	}
	return t.UnixMilli(), nil
}

func (r *ActionRequest) toPayload() (ActionPayload, error) {
	p := ActionPayload{
		To: r.To, Cc: r.Cc, Bcc: r.Bcc, Subject: r.Subject, Body: r.Body, HTMLBody: r.HTMLBody,
		MessageID: r.MessageID, ThreadID: r.ThreadID, ReplyAll: r.ReplyAll, Attachments: r.Attachments,
		MessageIDs: dedupe(r.MessageIDs), ThreadIDs: dedupe(r.ThreadIDs),
		AddLabelIDs: dedupe(r.AddLabelIDs), RemoveLabelIDs: dedupe(r.RemoveLabelIDs), Trash: r.Trash, Untrash: r.Untrash,
		DraftID: r.DraftID, DraftMessageID: r.DraftMessageID, DropAttachments: r.DropAttachments,
	}
	if len(r.IdempotencyKey) > maxIdemKey || hasControl(r.IdempotencyKey) {
		return p, fmt.Errorf("idempotencyKey: at most %d characters, no line breaks", maxIdemKey)
	}
	allowed, ok := actionFields[r.Type]
	if !ok {
		return p, errors.New("type must be " + actionTypeNames)
	}
	allowedSet := strings.Fields(allowed)
	for _, f := range r.setFields() {
		if !slices.Contains(allowedSet, f) {
			if (r.Type == "reply" || r.Type == "draft_reply") && (f == "to" || f == "subject") {
				return p, errors.New("reply does not take to/subject: Gmail addresses the reply and keeps the thread subject (use cc/bcc to add people)")
			}
			return p, fmt.Errorf("%s is not valid for type %q", f, r.Type)
		}
	}
	if r.SendAt != "" && !sendsMail(r.Type) {
		return p, fmt.Errorf("sendAt is only valid for types that send mail (send, reply, forward, draft_send)")
	}

	switch r.Type {
	case "modify":
		return p, validateModify(&p)
	case "draft_delete", "draft_send":
		return p, validateDraftRef(&p)
	}

	if !utf8.ValidString(r.Subject) || !utf8.ValidString(r.Body) || !utf8.ValidString(r.HTMLBody) {
		return p, errors.New("subject and bodies must be valid UTF-8")
	}
	if len(r.Body) > maxActionBody {
		return p, fmt.Errorf("body: longer than %d bytes", maxActionBody)
	}
	if len(r.HTMLBody) > maxActionHTMLBody {
		return p, fmt.Errorf("htmlBody: longer than %d bytes", maxActionHTMLBody)
	}
	forward := r.Type == "forward" || r.Type == "draft_forward"
	if !forward && strings.TrimSpace(r.Body) == "" && strings.TrimSpace(r.HTMLBody) == "" {
		return p, errors.New("body (or htmlBody) is required")
	}
	if strings.TrimSpace(p.Body) == "" && p.HTMLBody != "" {
		p.Body = convert.HTMLToText(p.HTMLBody)
	}
	if err := validateAddressList("to", r.To); err != nil {
		return p, err
	}
	if err := validateAddressList("cc", r.Cc); err != nil {
		return p, err
	}
	if err := validateAddressList("bcc", r.Bcc); err != nil {
		return p, err
	}
	if err := validateAttachmentRefs(r.Attachments); err != nil {
		return p, err
	}

	switch r.Type {
	case "send":
		if len(r.To) == 0 {
			return p, errors.New("to: at least one recipient is required")
		}
		if strings.TrimSpace(r.Subject) == "" {
			return p, errors.New("subject is required")
		}
	case "reply", "draft_reply":
		if r.MessageID == "" && r.ThreadID == "" {
			return p, errors.New("reply needs messageId (preferred) or threadId")
		}
		if r.MessageID != "" && !gmailIDPattern.MatchString(r.MessageID) {
			return p, errors.New("messageId: invalid Gmail message id")
		}
		if r.ThreadID != "" && !gmailIDPattern.MatchString(r.ThreadID) {
			return p, errors.New("threadId: invalid Gmail thread id")
		}
	case "forward", "draft_forward":
		if !gmailIDPattern.MatchString(r.MessageID) {
			return p, errors.New("forward needs messageId: the Gmail message id of the email to forward")
		}
		if len(r.To) == 0 && r.Type == "forward" {
			return p, errors.New("to: at least one recipient is required")
		}
	case "draft_update":
		if err := validateDraftRef(&p); err != nil {
			return p, err
		}
		if r.DraftMessageID == "" {
			return p, errors.New("draftMessageId is required: the draft's current message id, so a draft edited in Gmail meanwhile is not overwritten")
		}
	}
	if hasControl(r.Subject) || len(r.Subject) > maxActionSubject {
		return p, fmt.Errorf("subject: at most %d bytes, no line breaks", maxActionSubject)
	}
	if len(r.To)+len(r.Cc)+len(r.Bcc) > maxRecipients {
		return p, fmt.Errorf("at most %d recipients in total", maxRecipients)
	}
	return p, nil
}

func validateDraftRef(p *ActionPayload) error {
	if !gmailIDPattern.MatchString(p.DraftID) {
		return errors.New("draftId: missing or invalid Gmail draft id")
	}
	if p.DraftMessageID != "" && !gmailIDPattern.MatchString(p.DraftMessageID) {
		return errors.New("draftMessageId: invalid Gmail message id")
	}
	return nil
}

func validateModify(p *ActionPayload) error {
	n := len(p.MessageIDs) + len(p.ThreadIDs)
	if n == 0 {
		return errors.New("modify needs messageIds and/or threadIds")
	}
	if n > maxModifyTargets {
		return fmt.Errorf("modify: at most %d emails and conversations at a time", maxModifyTargets)
	}
	if err := validateIDs("messageIds", p.MessageIDs, gmailIDPattern); err != nil {
		return err
	}
	if err := validateIDs("threadIds", p.ThreadIDs, gmailIDPattern); err != nil {
		return err
	}
	if err := validateIDs("addLabelIds", p.AddLabelIDs, labelIDPattern); err != nil {
		return err
	}
	if err := validateIDs("removeLabelIds", p.RemoveLabelIDs, labelIDPattern); err != nil {
		return err
	}
	for _, l := range slices.Concat(p.AddLabelIDs, p.RemoveLabelIDs) {
		if labelsNotModifiable[l] {
			return fmt.Errorf("label %s cannot be added or removed (use trash/untrash for the trash)", l)
		}
	}
	for _, l := range p.AddLabelIDs {
		if slices.Contains(p.RemoveLabelIDs, l) {
			return fmt.Errorf("label %s is both added and removed", l)
		}
	}
	if p.Trash && p.Untrash {
		return errors.New("trash and untrash cannot both be set")
	}
	if len(p.AddLabelIDs)+len(p.RemoveLabelIDs) == 0 && !p.Trash && !p.Untrash {
		return errors.New("modify needs a change: addLabelIds, removeLabelIds, trash or untrash")
	}
	if len(p.AddLabelIDs)+len(p.RemoveLabelIDs) > 20 {
		return errors.New("modify: at most 20 label changes at a time")
	}
	return nil
}

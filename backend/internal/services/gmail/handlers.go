package gmail

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/server"
)

func expectDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != want {
		return fmt.Errorf(`invalid JSON: expected {"messages": [ ... ]}`)
	}
	return nil
}

// decodeMessageBatch streams {"messages":[...]} one element at a time, so peak
// memory is the decoded batch rather than raw body plus decoded batch.
func decodeMessageBatch(r io.Reader) ([]MessageIn, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := expectDelim(dec, '{'); err != nil {
		return nil, err
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if key, ok := tok.(string); !ok || key != "messages" {
		return nil, errors.New(`invalid JSON: expected {"messages": [ ... ]}`)
	}
	if err := expectDelim(dec, '['); err != nil {
		return nil, err
	}
	var msgs []MessageIn
	for dec.More() {
		if len(msgs) == maxBatchMessages {
			return nil, fmt.Errorf("batch has more than %d messages", maxBatchMessages)
		}
		var m MessageIn
		if err := dec.Decode(&m); err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", len(msgs), err)
		}
		msgs = append(msgs, m)
	}
	if err := expectDelim(dec, ']'); err != nil {
		return nil, err
	}
	if err := expectDelim(dec, '}'); err != nil {
		return nil, errors.New(`invalid JSON: only the "messages" field is allowed`)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("invalid JSON: unexpected data after the object")
	}
	if len(msgs) == 0 {
		return nil, errors.New("messages must not be empty")
	}
	return msgs, nil
}

func (s *Service) ingest(reg server.RouteRegistrar, w http.ResponseWriter, r *http.Request, msgs []MessageIn) {
	sum, err := s.IngestMessages(r.Context(), msgs, s.nowMS())
	if err != nil {
		reg.StoreError(w, r, err)
		return
	}
	s.log.Info("ingest", "received", sum.Received, "inserted", sum.Inserted, "updated", sum.Updated,
		"unchanged", sum.Unchanged, "rejected", sum.Rejected)
	for _, res := range sum.Results {
		if res.Status == "rejected" {
			s.log.Warn("ingest rejected item", "id", res.ID, "reason", res.Error)
		}
	}
	server.WriteJSON(w, http.StatusOK, sum)
}

func (s *Service) handleIngestBatch(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		msgs, err := decodeMessageBatch(r.Body)
		if err != nil {
			server.BadRequest(w, err)
			return
		}
		s.ingest(reg, w, r, msgs)
	}
}

func (s *Service) handleIngestOne(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var m MessageIn
		if err := server.DecodeJSON(r.Body, &m); err != nil {
			server.BadRequest(w, err)
			return
		}
		s.ingest(reg, w, r, []MessageIn{m})
	}
}

func validateIDList(ids []string) error {
	if len(ids) > maxIDsPerRequest {
		return fmt.Errorf("at most %d ids per request", maxIDsPerRequest)
	}
	for i, id := range ids {
		if !gmailIDPattern.MatchString(id) {
			return fmt.Errorf("ids[%d]: invalid Gmail message id", i)
		}
	}
	return nil
}

func (s *Service) handleKnown(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			IDs []string `json:"ids"`
		}
		if err := server.DecodeJSON(r.Body, &req); err != nil {
			server.BadRequest(w, err)
			return
		}
		if err := validateIDList(req.IDs); err != nil {
			server.BadRequest(w, err)
			return
		}
		unknown, err := s.UnknownIDs(r.Context(), req.IDs)
		if err != nil {
			reg.StoreError(w, r, err)
			return
		}
		server.MarkQuiet(w)
		server.WriteJSON(w, http.StatusOK, map[string]any{"received": len(req.IDs), "unknown": unknown})
	}
}

func (s *Service) handleState(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Updates []StateUpdate `json:"updates"`
		}
		if err := server.DecodeJSON(r.Body, &req); err != nil {
			server.BadRequest(w, err)
			return
		}
		if len(req.Updates) == 0 || len(req.Updates) > maxIDsPerRequest {
			server.BadRequest(w, fmt.Errorf("updates must contain 1 to %d items", maxIDsPerRequest))
			return
		}
		sum, err := s.ApplyStateUpdates(r.Context(), req.Updates, s.nowMS())
		if err != nil {
			reg.StoreError(w, r, err)
			return
		}
		if sum.Updated == 0 && sum.Rejected == 0 {
			server.MarkQuiet(w)
		} else {
			s.log.Info("state", "received", sum.Received, "updated", sum.Updated, "unknown", len(sum.Unknown), "rejected", sum.Rejected)
		}
		server.WriteJSON(w, http.StatusOK, sum)
	}
}

func (s *Service) handleLabels(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Labels []LabelIn `json:"labels"`
		}
		if err := server.DecodeJSON(r.Body, &req); err != nil {
			server.BadRequest(w, err)
			return
		}
		if len(req.Labels) > maxLabelsTotal {
			server.BadRequest(w, fmt.Errorf("at most %d labels", maxLabelsTotal))
			return
		}
		for i, l := range req.Labels {
			if !labelIDPattern.MatchString(l.ID) || l.Name == "" || len(l.Name) > 512 || len(l.Type) > 16 {
				server.BadRequest(w, fmt.Errorf("labels[%d]: invalid id, name or type", i))
				return
			}
		}
		n, err := s.ReplaceLabels(r.Context(), req.Labels, s.nowMS())
		if err != nil {
			reg.StoreError(w, r, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, map[string]any{"stored": n})
	}
}

func (s *Service) handleDrafts(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req DraftSyncRequest
		if err := server.DecodeJSON(r.Body, &req); err != nil {
			server.BadRequest(w, err)
			return
		}
		if err := req.validate(); err != nil {
			server.BadRequest(w, err)
			return
		}
		sum, err := s.SyncDrafts(r.Context(), req, s.nowMS())
		if err != nil {
			reg.StoreError(w, r, err)
			return
		}
		if sum.Stored > 0 || sum.Removed > 0 {
			s.log.Info("drafts synced", "drafts", sum.Drafts, "stored", sum.Stored, "removed", sum.Removed, "need", len(sum.Need))
		}
		server.WriteJSON(w, http.StatusOK, sum)
	}
}

func (s *Service) handleAttachmentMetadata(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []MessageAttachments `json:"messages"`
		}
		if err := server.DecodeJSON(r.Body, &req); err != nil {
			server.BadRequest(w, err)
			return
		}
		if len(req.Messages) == 0 || len(req.Messages) > maxBatchMessages {
			server.BadRequest(w, fmt.Errorf("messages must contain 1 to %d items", maxBatchMessages))
			return
		}
		sum, err := s.ReplaceAttachments(r.Context(), req.Messages, s.nowMS())
		if err != nil {
			reg.StoreError(w, r, err)
			return
		}
		s.log.Info("attachment metadata", "received", sum.Received, "updated", sum.Updated, "unknown", len(sum.Unknown), "rejected", sum.Rejected)
		server.WriteJSON(w, http.StatusOK, sum)
	}
}

func parseSearch(q url.Values) (SearchParams, error) {
	p := SearchParams{
		Text: q.Get("q"), FTS: q.Get("fts"), From: q.Get("from"), To: q.Get("to"),
		Subject: q.Get("subject"), Label: q.Get("label"), ThreadID: q.Get("threadId"),
	}
	for _, v := range []string{p.Text, p.FTS, p.From, p.To, p.Subject, p.Label, p.ThreadID} {
		if len(v) > 500 {
			return p, errors.New("query parameters must be at most 500 bytes")
		}
	}
	var err error
	if p.Unread, err = server.BoolParam(q, "unread"); err != nil {
		return p, err
	}
	if p.Starred, err = server.BoolParam(q, "starred"); err != nil {
		return p, err
	}
	if p.InInbox, err = server.BoolParam(q, "inbox"); err != nil {
		return p, err
	}
	if b, err := server.BoolParam(q, "includeTrash"); err != nil {
		return p, err
	} else if b != nil {
		p.WithTrash = *b
	}
	for name, dst := range map[string]*int64{"after": &p.After, "before": &p.Before} {
		if v := q.Get(name); v != "" {
			if *dst, err = server.ParseTimeParam(v); err != nil {
				return p, fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	if p.Limit, err = server.IntParam(q, "limit", 20, 1, 100); err != nil {
		return p, err
	}
	if c := q.Get("cursor"); c != "" {
		ts, id, ok := strings.Cut(c, ":")
		n, err := strconv.ParseInt(ts, 10, 64)
		if !ok || err != nil || !gmailIDPattern.MatchString(id) {
			return p, errors.New("cursor: invalid (use nextCursor from a previous response)")
		}
		p.CursorTS, p.CursorID = n, id
	}
	return p, nil
}

func (s *Service) handleSearch(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := parseSearch(r.URL.Query())
		if err != nil {
			server.BadRequest(w, err)
			return
		}
		msgs, next, err := s.Search(r.Context(), p)
		if err != nil {
			reg.StoreError(w, r, err)
			return
		}
		resp := map[string]any{"messages": msgs}
		if next != "" {
			resp["nextCursor"] = next
		}
		server.WriteJSON(w, http.StatusOK, resp)
	}
}

func (s *Service) handleGetMessage(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		withHTML, err := server.BoolParam(r.URL.Query(), "html")
		if err != nil {
			server.BadRequest(w, err)
			return
		}
		m, err := s.GetMessage(r.Context(), r.PathValue("id"), withHTML != nil && *withHTML)
		if err != nil {
			reg.StoreError(w, r, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, map[string]any{"message": m})
	}
}

func (s *Service) handleGetThread(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, err := server.IntParam(q, "limit", 50, 1, 100)
		if err != nil {
			server.BadRequest(w, err)
			return
		}
		bodyChars, err := server.IntParam(q, "bodyChars", 20000, 0, 200000)
		if err != nil {
			server.BadRequest(w, err)
			return
		}
		msgs, err := s.GetThread(r.Context(), r.PathValue("id"), limit, bodyChars)
		if err != nil {
			reg.StoreError(w, r, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, map[string]any{"threadId": r.PathValue("id"), "messages": msgs})
	}
}

func (s *Service) handleStats(reg server.RouteRegistrar) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st, err := s.Stats(r.Context())
		if err != nil {
			reg.StoreError(w, r, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, st)
	}
}

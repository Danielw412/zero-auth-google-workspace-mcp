package gmail

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

// Live Gmail settings tools (filters, label management, vacation responder)
// that call the Gmail REST API through Apps Script instead of the synced copy.

const settingsInstructions = `Gmail settings (live through Apps Script): list_gmail_filters and manage_gmail_filter (create, update, delete, or apply a filter's labels to existing mail; use dry_run first), manage_gmail_label (create, rename/recolor, delete labels), manage_vacation_responder (read or set the out-of-office auto-reply). Change settings only when the user asked.`

func (s *Service) settingsTools() []ws.Tool {
	return []ws.Tool{
		{
			Name: "list_gmail_filters", Title: "List Gmail filters", Tier: ws.Extended, Kind: ws.Read,
			Description: "List the Gmail filters (rules for incoming mail) with their criteria and actions; label IDs are shown with their names.",
			Schema:      `{"type":"object","properties":{},"additionalProperties":false}`,
			Run:         ws.Handler(s.listFilters),
		},
		{
			Name: "manage_gmail_filter", Title: "Manage Gmail filters", Tier: ws.Extended, Kind: ws.Destructive,
			Description: "Create, update, delete or apply a Gmail filter. criteria uses Gmail's filter fields (from, to, subject, query, negatedQuery, hasAttachment, excludeChats, size + sizeComparison larger|smaller); " +
				"filter_action uses addLabelIds, removeLabelIds (label names are accepted and resolved; system labels: INBOX, UNREAD, STARRED, IMPORTANT, TRASH, SPAM, CATEGORY_*) and forward (an already verified forwarding address). " +
				"update: Gmail cannot edit filters, so a new filter is created first and the old one deleted (the ID changes); a given criteria or filter_action replaces that whole object. " +
				"apply: runs a filter's label actions on mail already in the mailbox (filters only act on new mail) for filter_id or criteria + filter_action; use dry_run=true first to see the query and match count. Only when the user asked.",
			Schema: `{"type":"object","properties":{
				"action":{"type":"string","enum":["create","update","delete","apply"]},
				"criteria":{"type":"object","description":"Gmail filter criteria"},
				"filter_action":{"type":"object","description":"Gmail filter action"},
				"filter_id":{"type":"string"},
				"dry_run":{"type":"boolean","description":"apply: only count matches"},
				"max_messages":{"type":"integer","minimum":1,"maximum":20000,"description":"apply: most messages to change (default 5000)"}},
				"required":["action"],"additionalProperties":false}`,
			Run: ws.Handler(s.manageFilter),
		},
		{
			Name: "manage_gmail_label", Title: "Manage Gmail labels", Tier: ws.Extended, Kind: ws.Destructive,
			Description: "Create a Gmail label (nested labels use \"Parent/Child\" names), update one (rename, visibility, colors) or delete one (removes it from all mail; the mail stays). " +
				"Identify an existing label by label_id or its current name. Colors must come from Gmail's palette (e.g. #4a86e8 background, #ffffff text). The local label list refreshes on the next sync.",
			Schema: `{"type":"object","properties":{
				"action":{"type":"string","enum":["create","update","delete"]},
				"name":{"type":"string","description":"create: the new label's name; update/delete: the label to change (or use label_id)"},
				"new_name":{"type":"string","description":"update: rename to this"},
				"label_id":{"type":"string"},
				"label_list_visibility":{"type":"string","enum":["labelShow","labelShowIfUnread","labelHide"]},
				"message_list_visibility":{"type":"string","enum":["show","hide"]},
				"background_color":{"type":"string"},
				"text_color":{"type":"string"},
				"clear_color":{"type":"boolean"}},
				"required":["action"],"additionalProperties":false}`,
			Run: ws.Handler(s.manageLabel),
		},
		{
			Name: "manage_vacation_responder", Title: "Gmail vacation responder", Tier: ws.Complete, Kind: ws.Write, Idempotent: true,
			Description: "Read (action get) or set (enable/disable) Gmail's vacation auto-reply. enable needs subject or body; start_time/end_time (RFC 3339 or YYYY-MM-DD) limit when it is active; restrict_to_contacts / restrict_to_domain limit who gets replies. Only when the user asked.",
			Schema: `{"type":"object","properties":{
				"action":{"type":"string","enum":["get","enable","disable"]},
				"subject":{"type":"string"},
				"body":{"type":"string","description":"Plain-text reply"},
				"start_time":{"type":"string"},"end_time":{"type":"string"},
				"restrict_to_contacts":{"type":"boolean"},"restrict_to_domain":{"type":"boolean"}},
				"required":["action"],"additionalProperties":false}`,
			Run: ws.Handler(s.manageVacation),
		},
	}
}

type gLabel struct {
	ID                    string `json:"id"`
	Name                  string `json:"name"`
	Type                  string `json:"type,omitempty"`
	LabelListVisibility   string `json:"labelListVisibility,omitempty"`
	MessageListVisibility string `json:"messageListVisibility,omitempty"`
	Color                 *struct {
		BackgroundColor string `json:"backgroundColor"`
		TextColor       string `json:"textColor"`
	} `json:"color,omitempty"`
}

func (s *Service) gmailLabels(ctx context.Context) ([]gLabel, error) {
	var out struct {
		Labels []gLabel `json:"labels"`
	}
	if err := s.kit.API.Get(ctx, gapi.Gmail, "/labels", nil, &out); err != nil {
		return nil, err
	}
	return out.Labels, nil
}

// resolveLabels maps label names (case-insensitive) or IDs to IDs.
func resolveLabels(labels []gLabel, vals []string) ([]string, error) {
	var out []string
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		id := ""
		for _, l := range labels {
			if l.ID == v {
				id = l.ID
				break
			}
		}
		if id == "" {
			for _, l := range labels {
				if strings.EqualFold(l.Name, v) {
					id = l.ID
					break
				}
			}
		}
		if id == "" {
			return nil, mcp.UserErr("no Gmail label named or with ID %q (create it with manage_gmail_label first)", v)
		}
		out = append(out, id)
	}
	return out, nil
}

func labelNames(labels []gLabel, ids []string) []string {
	var out []string
	for _, id := range ids {
		name := id
		for _, l := range labels {
			if l.ID == id {
				name = l.Name
			}
		}
		out = append(out, name)
	}
	return out
}

type gFilter struct {
	ID       string         `json:"id"`
	Criteria map[string]any `json:"criteria"`
	Action   map[string]any `json:"action"`
}

func anyStrings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func describeFilter(f gFilter, labels []gLabel) map[string]any {
	m := map[string]any{"filter_id": f.ID, "criteria": f.Criteria}
	act := map[string]any{}
	for k, v := range f.Action {
		act[k] = v
	}
	if ids := anyStrings(f.Action["addLabelIds"]); len(ids) > 0 {
		act["addLabels"] = labelNames(labels, ids)
	}
	if ids := anyStrings(f.Action["removeLabelIds"]); len(ids) > 0 {
		act["removeLabels"] = labelNames(labels, ids)
	}
	m["action"] = act
	return m
}

func (s *Service) listFilters(ctx context.Context, _ struct{}) (any, error) {
	var out struct {
		Filter []gFilter `json:"filter"`
	}
	if err := s.kit.API.Get(ctx, gapi.Gmail, "/settings/filters", nil, &out); err != nil {
		return nil, err
	}
	labels, err := s.gmailLabels(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]map[string]any, 0, len(out.Filter))
	for _, f := range out.Filter {
		list = append(list, describeFilter(f, labels))
	}
	return map[string]any{"filters": list, "count": len(list)}, nil
}

type filterArgs struct {
	Action       string     `json:"action"`
	Criteria     ws.JSONArg `json:"criteria"`
	FilterAction ws.JSONArg `json:"filter_action"`
	FilterID     string     `json:"filter_id"`
	DryRun       bool       `json:"dry_run"`
	MaxMessages  int        `json:"max_messages"`
}

// normalizeAction resolves label names in a filter action.
func normalizeAction(act map[string]any, labels []gLabel) (map[string]any, error) {
	for _, k := range []string{"addLabelIds", "removeLabelIds"} {
		v, ok := act[k]
		if !ok {
			continue
		}
		var vals []string
		switch x := v.(type) {
		case string:
			vals = strings.Split(x, ",")
		default:
			vals = anyStrings(x)
		}
		ids, err := resolveLabels(labels, vals)
		if err != nil {
			return nil, err
		}
		act[k] = ids
	}
	return act, nil
}

func (s *Service) manageFilter(ctx context.Context, a filterArgs) (any, error) {
	var criteria, act map[string]any
	if err := a.Criteria.Decode(&criteria); err != nil {
		return nil, err
	}
	if err := a.FilterAction.Decode(&act); err != nil {
		return nil, err
	}
	filterPath := func() string { return gapi.Path("/settings/filters/%s", a.FilterID) }
	getOld := func() (*gFilter, error) {
		if err := ws.CheckID("filter_id", a.FilterID); err != nil {
			return nil, err
		}
		var f gFilter
		if err := s.kit.API.Get(ctx, gapi.Gmail, filterPath(), nil, &f); err != nil {
			return nil, err
		}
		return &f, nil
	}
	var labels []gLabel
	if act != nil {
		var err error
		if labels, err = s.gmailLabels(ctx); err != nil {
			return nil, err
		}
		if act, err = normalizeAction(act, labels); err != nil {
			return nil, err
		}
	}
	switch a.Action {
	case "create":
		if len(criteria) == 0 || len(act) == 0 {
			return nil, mcp.UserErr("criteria and filter_action are required to create a filter")
		}
		var f gFilter
		if err := s.kit.API.Post(ctx, gapi.Gmail, "/settings/filters", nil, map[string]any{"criteria": criteria, "action": act}, &f); err != nil {
			return nil, err
		}
		return map[string]any{"created": true, "filter": describeFilter(f, labels)}, nil
	case "delete":
		old, err := getOld()
		if err != nil {
			return nil, err
		}
		if err := s.kit.API.Delete(ctx, gapi.Gmail, filterPath(), nil); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "filter_id": a.FilterID, "criteria": old.Criteria, "action": old.Action}, nil
	case "update":
		if len(criteria) == 0 && len(act) == 0 {
			return nil, mcp.UserErr("give criteria and/or filter_action to update a filter")
		}
		old, err := getOld()
		if err != nil {
			return nil, err
		}
		if len(criteria) == 0 {
			criteria = old.Criteria
		}
		if len(act) == 0 {
			act = old.Action
		}
		var f gFilter
		if err := s.kit.API.Post(ctx, gapi.Gmail, "/settings/filters", nil, map[string]any{"criteria": criteria, "action": act}, &f); err != nil {
			return nil, err
		}
		if err := s.kit.API.Delete(ctx, gapi.Gmail, filterPath(), nil); err != nil {
			// The delete may have happened even though it reported an error:
			// look (with a fresh context, as the caller's may be done).
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			gerr := s.kit.API.Get(cctx, gapi.Gmail, filterPath(), nil, nil)
			cancel()
			switch {
			case gapi.IsNotFound(gerr):
				// Deleted after all.
			case gerr == nil:
				return nil, mcp.UserErr("created the new filter %s but could not delete the old filter %s, so both are active now: "+
					"delete %s with manage_gmail_filter (%v)", f.ID, a.FilterID, a.FilterID, err)
			default:
				return nil, mcp.UserErr("created the new filter %s; deleting the old filter %s may or may not have worked (%v). "+
					"Check with list_gmail_filters and delete %s if it is still there", f.ID, a.FilterID, err, a.FilterID)
			}
		}
		return map[string]any{"updated": true, "old_filter_id": a.FilterID, "new_filter_id": f.ID, "criteria": f.Criteria, "action": f.Action}, nil
	case "apply":
		if a.FilterID != "" {
			old, err := getOld()
			if err != nil {
				return nil, err
			}
			criteria, act = old.Criteria, old.Action
		}
		if len(criteria) == 0 || len(act) == 0 {
			return nil, mcp.UserErr("apply needs filter_id, or both criteria and filter_action")
		}
		return s.applyFilter(ctx, criteria, act, a.DryRun, ws.Clamp(a.MaxMessages, 5000, 1, 20000))
	}
	return nil, ws.OneOf("action", a.Action, "create", "update", "delete", "apply")
}

// searchTerm writes a filter criteria value as one Gmail search operand:
// values already using search syntax (OR, braces, parentheses, quotes) are
// grouped as they are; other multi-word values are exact phrases, as in filters.
func searchTerm(v any) string {
	t := strings.TrimSpace(fmt.Sprint(v))
	switch {
	case strings.ContainsAny(t, "(){}\"") || strings.Contains(t, " OR "):
		return "(" + t + ")"
	case strings.ContainsAny(t, " \t"):
		return `"` + t + `"`
	}
	return t
}

// filterQuery turns filter criteria into the equivalent Gmail search query.
func filterQuery(c map[string]any) (string, error) {
	var parts []string
	str := func(k string) string { v, _ := c[k].(string); return strings.TrimSpace(v) }
	if v := str("from"); v != "" {
		parts = append(parts, "from:"+searchTerm(v))
	}
	if v := str("to"); v != "" {
		parts = append(parts, "to:"+searchTerm(v))
	}
	if v := str("subject"); v != "" {
		parts = append(parts, "subject:"+searchTerm(v))
	}
	if v := str("query"); v != "" {
		parts = append(parts, "("+v+")")
	}
	if v := str("negatedQuery"); v != "" {
		parts = append(parts, "-("+v+")")
	}
	if b, _ := c["hasAttachment"].(bool); b {
		parts = append(parts, "has:attachment")
	}
	if b, _ := c["excludeChats"].(bool); b && len(parts) > 0 {
		parts = append(parts, "-in:chats")
	}
	if size, ok := c["size"].(float64); ok && size > 0 {
		op := str("sizeComparison")
		if op != "larger" && op != "smaller" {
			return "", mcp.UserErr("size criteria need sizeComparison \"larger\" or \"smaller\"")
		}
		parts = append(parts, op+":"+strconv.FormatInt(int64(size), 10))
	}
	return strings.Join(parts, " "), nil
}

func (s *Service) applyFilter(ctx context.Context, criteria, act map[string]any, dryRun bool, maxMessages int) (any, error) {
	query, err := filterQuery(criteria)
	if err != nil {
		return nil, err
	}
	if query == "" {
		return nil, mcp.UserErr("the filter criteria give an empty search query; refusing to change all mail")
	}
	add, remove := anyStrings(act["addLabelIds"]), anyStrings(act["removeLabelIds"])
	if ids, ok := act["addLabelIds"].([]string); ok {
		add = ids
	}
	if ids, ok := act["removeLabelIds"].([]string); ok {
		remove = ids
	}
	var notes []string
	if act["forward"] != nil {
		notes = append(notes, "Forwarding is not applied to existing mail.")
	}
	var ids []string
	token := ""
	truncated := false
	for len(ids) < maxMessages {
		var page struct {
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := s.kit.API.Get(ctx, gapi.Gmail, "/messages", gapi.Q("q", query, "maxResults", "500", "pageToken", token), &page); err != nil {
			return nil, err
		}
		for _, m := range page.Messages {
			ids = append(ids, m.ID)
		}
		token = page.NextPageToken
		if token == "" {
			break
		}
	}
	if len(ids) > maxMessages || token != "" {
		truncated = true
	}
	ids = ids[:min(len(ids), maxMessages)]
	applied := 0
	if len(add) == 0 && len(remove) == 0 {
		notes = append(notes, "The filter has no label actions; nothing to apply.")
	} else if !dryRun {
		for start := 0; start < len(ids); start += 1000 {
			chunk := ids[start:min(len(ids), start+1000)]
			body := map[string]any{"ids": chunk}
			if len(add) > 0 {
				body["addLabelIds"] = add
			}
			if len(remove) > 0 {
				body["removeLabelIds"] = remove
			}
			if err := s.kit.API.Post(ctx, gapi.Gmail, "/messages/batchModify", nil, body, nil); err != nil {
				msg := err.Error()
				if ufe, ok := err.(interface{ UserFacing() string }); ok {
					msg = ufe.UserFacing()
				}
				return nil, mcp.UserErr("%d of %d matching messages were changed; the next %d may or may not have been: %s",
					applied, len(ids), len(chunk), msg)
			}
			applied += len(chunk)
		}
	}
	out := map[string]any{"dry_run": dryRun, "query": query, "matched": len(ids), "truncated": truncated, "applied": applied,
		"add_label_ids": add, "remove_label_ids": remove}
	if len(notes) > 0 {
		out["notes"] = notes
	}
	if applied > 0 {
		out["note"] = "The local copy of the mailbox catches up on the next sync (about a minute)."
	}
	return out, nil
}

type labelArgs struct {
	Action                string `json:"action"`
	Name                  string `json:"name"`
	NewName               string `json:"new_name"`
	LabelID               string `json:"label_id"`
	LabelListVisibility   string `json:"label_list_visibility"`
	MessageListVisibility string `json:"message_list_visibility"`
	BackgroundColor       string `json:"background_color"`
	TextColor             string `json:"text_color"`
	ClearColor            bool   `json:"clear_color"`
}

func (s *Service) manageLabel(ctx context.Context, a labelArgs) (any, error) {
	body := map[string]any{}
	if a.LabelListVisibility != "" {
		body["labelListVisibility"] = a.LabelListVisibility
	}
	if a.MessageListVisibility != "" {
		body["messageListVisibility"] = a.MessageListVisibility
	}
	if a.ClearColor {
		body["color"] = nil
	} else if a.BackgroundColor != "" || a.TextColor != "" {
		if a.BackgroundColor == "" || a.TextColor == "" {
			return nil, mcp.UserErr("give both background_color and text_color")
		}
		body["color"] = map[string]string{"backgroundColor": strings.ToLower(a.BackgroundColor), "textColor": strings.ToLower(a.TextColor)}
	}
	if a.Action == "create" {
		if err := ws.Need("name", a.Name); err != nil {
			return nil, err
		}
		body["name"] = strings.TrimSpace(a.Name)
		var l gLabel
		if err := s.kit.API.Post(ctx, gapi.Gmail, "/labels", nil, body, &l); err != nil {
			return nil, err
		}
		return map[string]any{"created": true, "label_id": l.ID, "name": l.Name}, nil
	}
	if a.Action != "update" && a.Action != "delete" {
		return nil, ws.OneOf("action", a.Action, "create", "update", "delete")
	}
	id := a.LabelID
	if id == "" {
		if err := ws.Need("name or label_id", a.Name); err != nil {
			return nil, err
		}
		labels, err := s.gmailLabels(ctx)
		if err != nil {
			return nil, err
		}
		ids, err := resolveLabels(labels, []string{a.Name})
		if err != nil {
			return nil, err
		}
		id = ids[0]
	}
	if !strings.HasPrefix(id, "Label_") {
		return nil, mcp.UserErr("%s is a system label and cannot be changed", id)
	}
	path := gapi.Path("/labels/%s", id)
	if a.Action == "delete" {
		if err := s.kit.API.Delete(ctx, gapi.Gmail, path, nil); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "label_id": id}, nil
	}
	if a.NewName != "" {
		body["name"] = strings.TrimSpace(a.NewName)
	}
	if len(body) == 0 {
		return nil, mcp.UserErr("nothing to update: give new_name, visibility or colors")
	}
	var l gLabel
	if err := s.kit.API.Patch(ctx, gapi.Gmail, path, nil, body, &l); err != nil {
		return nil, err
	}
	return map[string]any{"updated": true, "label_id": l.ID, "name": l.Name}, nil
}

type vacationArgs struct {
	Action             string `json:"action"`
	Subject            string `json:"subject"`
	Body               string `json:"body"`
	StartTime          string `json:"start_time"`
	EndTime            string `json:"end_time"`
	RestrictToContacts bool   `json:"restrict_to_contacts"`
	RestrictToDomain   bool   `json:"restrict_to_domain"`
}

func vacationTime(v string) (string, error) {
	v = strings.TrimSpace(v)
	if t, err := time.ParseInLocation("2006-01-02", v, time.Local); err == nil {
		return strconv.FormatInt(t.UnixMilli(), 10), nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return "", mcp.UserErr("%q is not a date (YYYY-MM-DD) or RFC 3339 time", v)
	}
	return strconv.FormatInt(t.UnixMilli(), 10), nil
}

func (s *Service) manageVacation(ctx context.Context, a vacationArgs) (any, error) {
	describe := func(raw map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range raw {
			out[k] = v
		}
		for _, k := range []string{"startTime", "endTime"} {
			if ms, ok := raw[k].(string); ok {
				if n, err := strconv.ParseInt(ms, 10, 64); err == nil {
					out[k] = time.UnixMilli(n).In(time.Local).Format(time.RFC3339)
				}
			}
		}
		return out
	}
	switch a.Action {
	case "get":
		var v map[string]any
		if err := s.kit.API.Get(ctx, gapi.Gmail, "/settings/vacation", nil, &v); err != nil {
			return nil, err
		}
		return describe(v), nil
	case "disable":
		var v map[string]any
		if err := s.kit.API.Put(ctx, gapi.Gmail, "/settings/vacation", nil, map[string]any{"enableAutoReply": false}, &v); err != nil {
			return nil, err
		}
		return map[string]any{"enabled": false, "settings": describe(v)}, nil
	case "enable":
		if strings.TrimSpace(a.Subject) == "" && strings.TrimSpace(a.Body) == "" {
			return nil, mcp.UserErr("give a subject or body for the auto-reply")
		}
		body := map[string]any{
			"enableAutoReply": true, "responseSubject": a.Subject, "responseBodyPlainText": a.Body,
			"restrictToContacts": a.RestrictToContacts, "restrictToDomain": a.RestrictToDomain,
		}
		for k, v := range map[string]string{"startTime": a.StartTime, "endTime": a.EndTime} {
			if v == "" {
				continue
			}
			ms, err := vacationTime(v)
			if err != nil {
				return nil, err
			}
			body[k] = ms
		}
		var v map[string]any
		if err := s.kit.API.Put(ctx, gapi.Gmail, "/settings/vacation", nil, body, &v); err != nil {
			return nil, err
		}
		return map[string]any{"enabled": true, "settings": describe(v)}, nil
	}
	return nil, ws.OneOf("action", a.Action, "get", "enable", "disable")
}

package calendar

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

// ---------------------------------------------------------------------------
// list_calendars

type calendarEntry struct {
	ID              string `json:"id"`
	Summary         string `json:"summary"`
	SummaryOverride string `json:"summaryOverride,omitempty"`
	Description     string `json:"description,omitempty"`
	Primary         bool   `json:"primary,omitempty"`
	AccessRole      string `json:"accessRole,omitempty"`
	TimeZone        string `json:"timeZone,omitempty"`
	BackgroundColor string `json:"backgroundColor,omitempty"`
	Hidden          bool   `json:"hidden,omitempty"`
	Selected        bool   `json:"selected,omitempty"`
}

func (c calendarEntry) view() map[string]any {
	m := map[string]any{"calendar_id": c.ID, "summary": c.Summary, "access_role": c.AccessRole, "time_zone": c.TimeZone}
	if c.SummaryOverride != "" && c.SummaryOverride != c.Summary {
		m["summary"], m["original_summary"] = c.SummaryOverride, c.Summary
	}
	if c.Primary {
		m["primary"] = true
	}
	if c.BackgroundColor != "" {
		m["color"] = c.BackgroundColor
	}
	if c.Description != "" {
		m["description"] = c.Description
	}
	if c.Hidden {
		m["hidden"] = true
	}
	if !c.Selected {
		m["shown_in_ui"] = false
	}
	return m
}

type listCalendarsArgs struct {
	MaxResults int    `json:"max_results"`
	PageToken  string `json:"page_token"`
	ShowHidden bool   `json:"show_hidden"`
}

func (s *Service) listCalendars(ctx context.Context, a listCalendarsArgs) (any, error) {
	q := gapi.Q("maxResults", strconv.Itoa(ws.Clamp(a.MaxResults, 100, 1, 250)), "pageToken", a.PageToken,
		"fields", "nextPageToken,items(id,summary,summaryOverride,description,primary,accessRole,timeZone,backgroundColor,hidden,selected)")
	if a.ShowHidden {
		q.Set("showHidden", "true")
	}
	var out struct {
		Items         []calendarEntry `json:"items"`
		NextPageToken string          `json:"nextPageToken"`
	}
	if err := s.API.Get(ctx, gapi.Calendar, "/users/me/calendarList", q, &out); err != nil {
		return nil, err
	}
	// Primary first, then owned, then the rest, keeping Google's order.
	rank := func(c calendarEntry) int {
		switch {
		case c.Primary:
			return 0
		case c.AccessRole == "owner":
			return 1
		}
		return 2
	}
	sort.SliceStable(out.Items, func(i, j int) bool { return rank(out.Items[i]) < rank(out.Items[j]) })
	cals := make([]map[string]any, 0, len(out.Items))
	for _, c := range out.Items {
		s.rememberZone(c.ID, c.TimeZone)
		if c.Primary {
			s.rememberZone("primary", c.TimeZone)
		}
		cals = append(cals, c.view())
	}
	res := map[string]any{"calendars": cals, "count": len(cals)}
	if out.NextPageToken != "" {
		res["next_page_token"] = out.NextPageToken
	}
	return res, nil
}

// ---------------------------------------------------------------------------
// manage_calendar

type manageCalendarArgs struct {
	Action            string  `json:"action"`
	CalendarID        string  `json:"calendar_id"`
	Summary           *string `json:"summary"`
	Description       *string `json:"description"`
	Timezone          string  `json:"timezone"`
	Role              string  `json:"role"`
	ScopeType         string  `json:"scope_type"`
	ScopeValue        string  `json:"scope_value"`
	RuleID            string  `json:"rule_id"`
	SendNotifications *bool   `json:"send_notifications"`
	MaxResults        int     `json:"max_results"`
	PageToken         string  `json:"page_token"`
}

var aclRoles = []string{"none", "freeBusyReader", "reader", "writerWithoutPrivateAccess", "writer", "owner"}

func aclRole(v, action string) (string, error) {
	if strings.TrimSpace(v) == "" {
		return "", mcp.UserErr("role is required for %s", action)
	}
	for _, r := range aclRoles {
		if strings.EqualFold(strings.TrimSpace(v), r) {
			return r, nil
		}
	}
	return "", mcp.UserErr("role must be one of %s (got %q)", strings.Join(aclRoles, ", "), v)
}

type aclRule struct {
	ID    string `json:"id"`
	Role  string `json:"role"`
	Scope struct {
		Type  string `json:"type"`
		Value string `json:"value,omitempty"`
	} `json:"scope"`
}

func (r aclRule) view() map[string]any {
	m := map[string]any{"rule_id": r.ID, "role": r.Role, "scope_type": r.Scope.Type}
	if r.Scope.Value != "" {
		m["scope_value"] = r.Scope.Value
	}
	return m
}

type calendarResource struct {
	ID          string `json:"id"`
	Summary     string `json:"summary"`
	Description string `json:"description,omitempty"`
	TimeZone    string `json:"timeZone,omitempty"`
}

func (c calendarResource) view() map[string]any {
	m := map[string]any{"calendar_id": c.ID, "summary": c.Summary, "time_zone": c.TimeZone}
	if c.Description != "" {
		m["description"] = c.Description
	}
	return m
}

func (s *Service) manageCalendar(ctx context.Context, a manageCalendarArgs) (any, error) {
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if action == "list_acl" {
		action = "list_sharing"
	}
	if err := ws.OneOf("action", action, "create", "update", "delete", "subscribe", "unsubscribe",
		"list_sharing", "share", "update_sharing", "unshare"); err != nil {
		return nil, err
	}
	if (action == "delete" || action == "subscribe" || action == "unsubscribe") && strings.TrimSpace(a.CalendarID) == "" {
		return nil, mcp.UserErr("calendar_id is required for %s", action)
	}
	cal, err := calendarIDArg("calendar_id", a.CalendarID)
	if err != nil {
		return nil, err
	}
	if a.Timezone != "" {
		if _, err := loadZone(a.Timezone); err != nil {
			return nil, err
		}
	}
	notify := a.SendNotifications == nil || *a.SendNotifications
	switch action {
	case "create":
		if a.Summary == nil || strings.TrimSpace(*a.Summary) == "" {
			return nil, mcp.UserErr("summary is required to create a calendar")
		}
		body := map[string]any{"summary": *a.Summary}
		if a.Description != nil && *a.Description != "" {
			body["description"] = *a.Description
		}
		if a.Timezone != "" {
			body["timeZone"] = a.Timezone
		}
		var c calendarResource
		if err := s.API.Post(ctx, gapi.Calendar, "/calendars", nil, body, &c); err != nil {
			return nil, err
		}
		s.rememberZone(c.ID, c.TimeZone)
		return map[string]any{"created": true, "calendar": c.view()}, nil
	case "update":
		body := map[string]any{}
		if a.Summary != nil {
			if strings.TrimSpace(*a.Summary) == "" {
				return nil, mcp.UserErr("summary cannot be empty")
			}
			body["summary"] = *a.Summary
		}
		if a.Description != nil {
			body["description"] = *a.Description
		}
		if a.Timezone != "" {
			body["timeZone"] = a.Timezone
		}
		if len(body) == 0 {
			return nil, mcp.UserErr("give summary, description or timezone to update")
		}
		var c calendarResource
		if err := s.API.Patch(ctx, gapi.Calendar, gapi.Path("/calendars/%s", cal), nil, body, &c); err != nil {
			return nil, err
		}
		s.rememberZone(cal, c.TimeZone)
		return map[string]any{"updated": true, "calendar": c.view()}, nil
	case "delete":
		if strings.EqualFold(cal, "primary") {
			return nil, mcp.UserErr("the primary calendar cannot be deleted")
		}
		if err := s.API.Delete(ctx, gapi.Calendar, gapi.Path("/calendars/%s", cal), nil); err != nil {
			if st := gapi.StatusOf(err); st == 403 || st == 404 {
				return nil, mcp.UserErr("could not delete calendar %q: only calendars the user owns can be deleted; use unsubscribe to remove someone else's calendar from the list. (%s)", cal, errText(err))
			}
			return nil, err
		}
		return map[string]any{"deleted": true, "calendar_id": cal}, nil
	case "subscribe":
		var c calendarEntry
		if err := s.API.Post(ctx, gapi.Calendar, "/users/me/calendarList", gapi.Q("fields", "id,summary,accessRole,timeZone,backgroundColor,primary,selected"),
			map[string]any{"id": cal}, &c); err != nil {
			return nil, err
		}
		return map[string]any{"subscribed": true, "calendar": c.view()}, nil
	case "unsubscribe":
		if strings.EqualFold(cal, "primary") {
			return nil, mcp.UserErr("the primary calendar cannot be removed from the list")
		}
		if err := s.API.Delete(ctx, gapi.Calendar, gapi.Path("/users/me/calendarList/%s", cal), nil); err != nil {
			return nil, err
		}
		return map[string]any{"unsubscribed": true, "calendar_id": cal}, nil
	case "list_sharing":
		q := gapi.Q("maxResults", strconv.Itoa(ws.Clamp(a.MaxResults, 100, 1, 250)), "pageToken", a.PageToken,
			"fields", "nextPageToken,items(id,role,scope)")
		var out struct {
			Items         []aclRule `json:"items"`
			NextPageToken string    `json:"nextPageToken"`
		}
		if err := s.API.Get(ctx, gapi.Calendar, gapi.Path("/calendars/%s/acl", cal), q, &out); err != nil {
			return nil, err
		}
		rules := make([]map[string]any, 0, len(out.Items))
		for _, r := range out.Items {
			rules = append(rules, r.view())
		}
		res := map[string]any{"calendar_id": cal, "rules": rules, "count": len(rules)}
		if out.NextPageToken != "" {
			res["next_page_token"] = out.NextPageToken
		}
		return res, nil
	case "share":
		role, err := aclRole(a.Role, action)
		if err != nil {
			return nil, err
		}
		scopeType := strings.ToLower(strings.TrimSpace(a.ScopeType))
		if scopeType == "" {
			scopeType = "user"
		}
		if err := ws.OneOf("scope_type", scopeType, "user", "group", "domain", "default"); err != nil {
			return nil, err
		}
		scope := map[string]any{"type": scopeType}
		value := strings.TrimSpace(a.ScopeValue)
		switch {
		case scopeType == "default" && value != "":
			return nil, mcp.UserErr("scope_value must be empty for scope_type default (the public)")
		case scopeType != "default" && value == "":
			return nil, mcp.UserErr("scope_value (an email address or domain) is required for scope_type %s", scopeType)
		case value != "":
			scope["value"] = value
		}
		var r aclRule
		q := gapi.Q("sendNotifications", strconv.FormatBool(notify))
		if err := s.API.Post(ctx, gapi.Calendar, gapi.Path("/calendars/%s/acl", cal), q, map[string]any{"role": role, "scope": scope}, &r); err != nil {
			return nil, err
		}
		return map[string]any{"shared": true, "calendar_id": cal, "rule": r.view()}, nil
	}

	// update_sharing, unshare
	rule := strings.TrimSpace(a.RuleID)
	if rule == "" {
		return nil, mcp.UserErr("rule_id is required for %s; use action list_sharing to find it", action)
	}
	if err := s.guardOwnerRule(ctx, cal, rule); err != nil {
		return nil, err
	}
	path := gapi.Path("/calendars/%s/acl/%s", cal, rule)
	if action == "update_sharing" {
		role, err := aclRole(a.Role, action)
		if err != nil {
			return nil, err
		}
		var r aclRule
		if err := s.API.Patch(ctx, gapi.Calendar, path, gapi.Q("sendNotifications", strconv.FormatBool(notify)), map[string]any{"role": role}, &r); err != nil {
			return nil, ruleNotFound(err, cal, rule)
		}
		return map[string]any{"updated": true, "calendar_id": cal, "rule": r.view()}, nil
	}
	if err := s.API.Delete(ctx, gapi.Calendar, path, nil); err != nil {
		return nil, ruleNotFound(err, cal, rule)
	}
	return map[string]any{"unshared": true, "calendar_id": cal, "rule_id": rule}, nil
}

// guardOwnerRule refuses to change the owner's own access to their primary
// calendar (it would fail or lock them out).
func (s *Service) guardOwnerRule(ctx context.Context, cal, rule string) error {
	if !strings.HasPrefix(strings.ToLower(rule), "user:") {
		return nil
	}
	who := rule[len("user:"):]
	primary := ""
	switch {
	case strings.EqualFold(cal, who):
		primary = cal
	case strings.EqualFold(cal, "primary"):
		var c calendarResource
		if err := s.API.Get(ctx, gapi.Calendar, "/calendars/primary", gapi.Q("fields", "id"), &c); err != nil {
			return err
		}
		primary = c.ID
	}
	if primary != "" && strings.EqualFold(primary, who) {
		return mcp.UserErr("rule %q is the owner's own access to their primary calendar and cannot be changed or removed", rule)
	}
	return nil
}

func ruleNotFound(err error, cal, rule string) error {
	if gapi.IsNotFound(err) {
		return mcp.UserErr("no sharing rule %q on calendar %q; use action list_sharing to see the rule IDs", rule, cal)
	}
	return err
}

// ---------------------------------------------------------------------------
// query_freebusy

type freeBusyArgs struct {
	TimeMin              string        `json:"time_min"`
	TimeMax              string        `json:"time_max"`
	CalendarIDs          ws.StringList `json:"calendar_ids"`
	Timezone             string        `json:"timezone"`
	GroupExpansionMax    int           `json:"group_expansion_max"`
	CalendarExpansionMax int           `json:"calendar_expansion_max"`
}

type period struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

func (s *Service) queryFreeBusy(ctx context.Context, a freeBusyArgs) (any, error) {
	if err := ws.Need("time_min", a.TimeMin, "time_max", a.TimeMax); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(a.CalendarIDs))
	for _, id := range a.CalendarIDs {
		c, err := calendarIDArg("calendar_ids", id)
		if err != nil {
			return nil, err
		}
		ids = append(ids, c)
	}
	if len(ids) == 0 {
		ids = []string{"primary"}
	}
	if len(ids) > 50 {
		return nil, mcp.UserErr("at most 50 calendars per query (got %d)", len(ids))
	}
	zone := strings.TrimSpace(a.Timezone)
	if zone != "" {
		if _, err := loadZone(zone); err != nil {
			return nil, err
		}
	}
	rng, err := s.listRange(ctx, "primary", zone, a.TimeMin, a.TimeMax, false)
	if err != nil {
		return nil, err
	}
	if zone == "" {
		// Report times in the user's zone (cached when listRange looked it up).
		if name, _, err := s.calendarZone(ctx, "primary"); err == nil {
			zone = name
		}
	}
	items := make([]map[string]any, len(ids))
	for i, id := range ids {
		items[i] = map[string]any{"id": id}
	}
	body := map[string]any{"timeMin": rng.min, "timeMax": rng.max, "items": items}
	if zone != "" {
		body["timeZone"] = zone
	}
	if a.GroupExpansionMax > 0 {
		body["groupExpansionMax"] = min(a.GroupExpansionMax, 100)
	}
	if a.CalendarExpansionMax > 0 {
		body["calendarExpansionMax"] = min(a.CalendarExpansionMax, 50)
	}
	var out struct {
		TimeMin   string `json:"timeMin"`
		TimeMax   string `json:"timeMax"`
		Calendars map[string]struct {
			Busy   []period `json:"busy"`
			Errors []struct {
				Domain string `json:"domain"`
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"calendars"`
		Groups map[string]struct {
			Calendars []string `json:"calendars"`
			Errors    []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"groups"`
	}
	// A POST that only reads: ReadOnly keeps the relay from reusing an
	// earlier answer for a later identical query.
	resp, err := s.API.Do(ctx, &gapi.Request{API: gapi.Calendar, Method: "POST", Path: "/freeBusy", Body: body, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	if err := resp.Decode(&out); err != nil {
		return nil, err
	}

	// Requested calendars first (in order), then calendars from groups.
	keys := make([]string, 0, len(out.Calendars))
	seen := map[string]bool{}
	for _, id := range ids {
		if _, ok := out.Calendars[id]; ok && !seen[id] {
			keys, seen[id] = append(keys, id), true
		}
	}
	var rest []string
	for id := range out.Calendars {
		if !seen[id] {
			rest = append(rest, id)
		}
	}
	sort.Strings(rest)
	keys = append(keys, rest...)

	var loc *time.Location
	if zone != "" {
		loc, _ = loadZone(zone)
	}
	cals := make([]map[string]any, 0, len(keys))
	var all []period
	failed := false
	for _, id := range keys {
		c := out.Calendars[id]
		m := map[string]any{"calendar_id": id}
		if len(c.Errors) > 0 {
			var reasons []string
			for _, e := range c.Errors {
				reasons = append(reasons, e.Reason)
			}
			m["error"] = freeBusyError(strings.Join(reasons, ", "))
			failed = true
		} else {
			busy := c.Busy
			if busy == nil {
				busy = []period{}
			}
			m["busy"] = busy
			all = append(all, busy...)
		}
		cals = append(cals, m)
	}
	res := map[string]any{"time_min": firstNonEmpty(out.TimeMin, rng.min), "time_max": firstNonEmpty(out.TimeMax, rng.max), "calendars": cals}
	if zone != "" {
		res["time_zone"] = zone
	}
	if len(out.Groups) > 0 {
		groups := map[string]any{}
		for g, v := range out.Groups {
			gm := map[string]any{"calendars": v.Calendars}
			if len(v.Errors) > 0 {
				gm["error"] = v.Errors[0].Reason
			}
			groups[g] = gm
		}
		res["groups"] = groups
	}
	if free, ok := freeSlots(rng.min, rng.max, all, loc); ok {
		res["free_slots"] = free
		if failed {
			res["free_slots_note"] = "calendars with an error are not included in free_slots"
		}
	}
	return res, nil
}

func freeBusyError(reason string) string {
	switch reason {
	case "notFound":
		return "notFound: no such calendar, or its free/busy is not shared with the user"
	case "groupTooBig":
		return "groupTooBig: the group has too many members to expand"
	case "tooManyCalendarsRequested":
		return "tooManyCalendarsRequested: ask for fewer calendars"
	}
	return reason
}

// freeSlots returns the gaps in [from, to) not covered by any busy period.
func freeSlots(from, to string, busy []period, loc *time.Location) ([]period, bool) {
	start, err1 := time.Parse(time.RFC3339, from)
	end, err2 := time.Parse(time.RFC3339, to)
	if err1 != nil || err2 != nil {
		return nil, false
	}
	type span struct{ s, e time.Time }
	var spans []span
	for _, b := range busy {
		bs, err1 := time.Parse(time.RFC3339, b.Start)
		be, err2 := time.Parse(time.RFC3339, b.End)
		if err1 != nil || err2 != nil {
			return nil, false
		}
		spans = append(spans, span{bs, be})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].s.Before(spans[j].s) })
	if loc == nil {
		loc = start.Location()
	}
	format := func(t time.Time) string { return t.In(loc).Format(time.RFC3339) }
	free := []period{}
	cur := start
	for _, sp := range spans {
		if sp.s.After(cur) {
			free = append(free, period{Start: format(cur), End: format(minTime(sp.s, end))})
		}
		if sp.e.After(cur) {
			cur = sp.e
		}
		if !cur.Before(end) {
			break
		}
	}
	if cur.Before(end) {
		free = append(free, period{Start: format(cur), End: format(end)})
	}
	return free, true
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

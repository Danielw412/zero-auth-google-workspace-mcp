package calendar

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

// statusType describes one kind of Workspace status event.
type statusType struct {
	eventType string // API eventType
	label     string // default title
	props     string // API properties field
	focus     bool   // focus time (description, chat status)
}

var (
	outOfOffice = statusType{eventType: "outOfOffice", label: "Out of Office", props: "outOfOfficeProperties"}
	focusTime   = statusType{eventType: "focusTime", label: "Focus Time", props: "focusTimeProperties", focus: true}
)

type statusArgs struct {
	Action          string    `json:"action"`
	CalendarID      string    `json:"calendar_id"`
	EventID         string    `json:"event_id"`
	StartTime       string    `json:"start_time"`
	EndTime         string    `json:"end_time"`
	Timezone        string    `json:"timezone"`
	Summary         *string   `json:"summary"`
	Description     *string   `json:"description"`
	ChatStatus      *string   `json:"chat_status"`
	AutoDeclineMode *string   `json:"auto_decline_mode"`
	DeclineMessage  *string   `json:"decline_message"`
	Recurrence      *lineList `json:"recurrence"`
	TimeMin         string    `json:"time_min"`
	TimeMax         string    `json:"time_max"`
	MaxResults      int       `json:"max_results"`
	PageToken       string    `json:"page_token"`
}

func checkDeclineMode(v string) error {
	return ws.OneOf("auto_decline_mode", v, "declineAllConflictingInvitations", "declineOnlyNewConflictingInvitations", "declineNone")
}

func (s *Service) manageStatus(ctx context.Context, st statusType, a statusArgs) (any, error) {
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if err := ws.OneOf("action", action, "create", "list", "update", "delete"); err != nil {
		return nil, err
	}
	cal, err := calendarIDArg("calendar_id", a.CalendarID)
	if err != nil {
		return nil, err
	}
	if a.AutoDeclineMode != nil {
		if err := checkDeclineMode(*a.AutoDeclineMode); err != nil {
			return nil, err
		}
	}
	if st.focus && a.ChatStatus != nil {
		if err := ws.OneOf("chat_status", *a.ChatStatus, "doNotDisturb", "available"); err != nil {
			return nil, err
		}
	}
	if !st.focus && (a.ChatStatus != nil || a.Description != nil) {
		return nil, mcp.UserErr("chat_status and description only apply to focus time")
	}
	switch action {
	case "list":
		return s.listStatus(ctx, st, cal, a)
	case "create":
		return s.createStatus(ctx, st, cal, a)
	}
	cal, id, err := s.eventTarget(ctx, a.CalendarID, a.EventID)
	if err != nil {
		return nil, err
	}
	// Make sure the event is of this type before changing or deleting it.
	var cur event
	if err := s.API.Get(ctx, gapi.Calendar, eventPath(cal, id), gapi.Q("fields", "id,summary,eventType,"+st.props), &cur); err != nil {
		return nil, notFound(err, cal, id)
	}
	if cur.EventType != st.eventType {
		t := cur.EventType
		if t == "" {
			t = "default"
		}
		return nil, mcp.UserErr("event %q (%q) has type %s, not %s; use manage_event for other events", id, cur.Summary, t, st.eventType)
	}
	if action == "delete" {
		if err := s.API.Delete(ctx, gapi.Calendar, eventPath(cal, id), nil); err != nil {
			return nil, notFound(err, cal, id)
		}
		return map[string]any{"deleted": true, "calendar_id": cal, "event_id": id, "event_type": st.eventType}, nil
	}
	return s.updateStatus(ctx, st, cal, id, &cur, a)
}

// statusTimes builds the start/end of a status event (date-times: a date is
// midnight in the zone).
func (s *Service) statusTimes(ctx context.Context, cal string, a statusArgs, recurring bool) (map[string]any, map[string]any, error) {
	start, err := optTime("start_time", a.StartTime)
	if err != nil {
		return nil, nil, err
	}
	end, err := optTime("end_time", a.EndTime)
	if err != nil {
		return nil, nil, err
	}
	if start == nil && end == nil {
		if a.Timezone != "" {
			return nil, nil, mcp.UserErr("timezone only applies together with start_time/end_time")
		}
		return nil, nil, nil
	}
	zones := s.resolver(ctx, cal, a.Timezone)
	need := func(t *timeArg) bool { return t != nil && (t.needsZone() || recurring) }
	var zone string
	var loc *time.Location
	if need(start) || need(end) || a.Timezone != "" {
		if zone, loc, err = zones.get(); err != nil {
			return nil, nil, err
		}
	}
	if start != nil && end != nil {
		sa, ea := start.at(loc), end.at(loc)
		if !ea.After(sa) {
			hint := ""
			if end.kind == kindDate {
				hint = " (the end is exclusive: one full day on " + end.date() + " ends " + end.t.AddDate(0, 0, 1).Format("2006-01-02") + ")"
			}
			return nil, nil, mcp.UserErr("end_time must be after start_time%s", hint)
		}
	}
	var sb, eb map[string]any
	if start != nil {
		sb = statusBoundary(*start, zone, loc)
	}
	if end != nil {
		eb = statusBoundary(*end, zone, loc)
	}
	return sb, eb, nil
}

func (s *Service) createStatus(ctx context.Context, st statusType, cal string, a statusArgs) (any, error) {
	if err := ws.Need("start_time", a.StartTime, "end_time", a.EndTime); err != nil {
		return nil, err
	}
	var recurrence []string
	if a.Recurrence != nil {
		var err error
		if recurrence, err = a.Recurrence.normalize("recurrence"); err != nil {
			return nil, err
		}
	}
	sb, eb, err := s.statusTimes(ctx, cal, a, len(recurrence) > 0)
	if err != nil {
		return nil, err
	}
	summary := st.label
	if a.Summary != nil && strings.TrimSpace(*a.Summary) != "" {
		summary = *a.Summary
	}
	props := map[string]any{"autoDeclineMode": "declineAllConflictingInvitations", "declineMessage": ""}
	if a.AutoDeclineMode != nil {
		props["autoDeclineMode"] = *a.AutoDeclineMode
	}
	if a.DeclineMessage != nil {
		props["declineMessage"] = *a.DeclineMessage
	}
	if st.focus {
		props["chatStatus"] = "doNotDisturb"
		if a.ChatStatus != nil {
			props["chatStatus"] = *a.ChatStatus
		}
	}
	body := map[string]any{"eventType": st.eventType, "summary": summary, "start": sb, "end": eb, st.props: props, "transparency": "opaque"}
	if st.focus && a.Description != nil && *a.Description != "" {
		body["description"] = *a.Description
	}
	if len(recurrence) > 0 {
		body["recurrence"] = recurrence
	}
	var e event
	if err := s.API.Post(ctx, gapi.Calendar, eventsPath(cal), gapi.Q("fields", statusFields(st)), body, &e); err != nil {
		return nil, err
	}
	return map[string]any{"created": true, "calendar_id": cal, "event": statusView(st, &e, "")}, nil
}

func (s *Service) updateStatus(ctx context.Context, st statusType, cal, id string, cur *event, a statusArgs) (any, error) {
	body := map[string]any{}
	if a.Summary != nil {
		body["summary"] = *a.Summary
	}
	if st.focus && a.Description != nil {
		body["description"] = *a.Description
	}
	var recurrence []string
	if a.Recurrence != nil {
		var err error
		if recurrence, err = a.Recurrence.normalize("recurrence"); err != nil {
			return nil, err
		}
		body["recurrence"] = recurrence
	}
	sb, eb, err := s.statusTimes(ctx, cal, a, len(recurrence) > 0)
	if err != nil {
		return nil, err
	}
	if sb != nil {
		body["start"] = sb
	}
	if eb != nil {
		body["end"] = eb
	}
	if a.AutoDeclineMode != nil || a.DeclineMessage != nil || (st.focus && a.ChatStatus != nil) {
		old := cur.OutOfOfficeProperties
		if st.focus {
			old = cur.FocusTimeProperties
		}
		if old == nil {
			old = &statusProps{}
		}
		props := map[string]any{"autoDeclineMode": firstNonEmpty(old.AutoDeclineMode, "declineAllConflictingInvitations"), "declineMessage": old.DeclineMessage}
		if a.AutoDeclineMode != nil {
			props["autoDeclineMode"] = *a.AutoDeclineMode
		}
		if a.DeclineMessage != nil {
			props["declineMessage"] = *a.DeclineMessage
		}
		if st.focus {
			if old.ChatStatus != "" {
				props["chatStatus"] = old.ChatStatus
			}
			if a.ChatStatus != nil {
				props["chatStatus"] = *a.ChatStatus
			}
		}
		body[st.props] = props
	}
	if len(body) == 0 {
		return nil, mcp.UserErr("give at least one field to change (start_time, end_time, summary, auto_decline_mode, decline_message, ...)")
	}
	var e event
	if err := s.API.Patch(ctx, gapi.Calendar, eventPath(cal, id), gapi.Q("fields", statusFields(st)), body, &e); err != nil {
		return nil, notFound(err, cal, id)
	}
	return map[string]any{"updated": true, "calendar_id": cal, "event": statusView(st, &e, "")}, nil
}

func (s *Service) listStatus(ctx context.Context, st statusType, cal string, a statusArgs) (any, error) {
	if a.Timezone != "" {
		if _, err := loadZone(a.Timezone); err != nil {
			return nil, err
		}
	}
	if a.PageToken != "" && strings.TrimSpace(a.TimeMin) == "" {
		return nil, mcp.UserErr("page_token needs time_min: pass the time_min returned with next_page_token")
	}
	rng, err := s.listRange(ctx, cal, a.Timezone, a.TimeMin, a.TimeMax, true)
	if err != nil {
		return nil, err
	}
	q := gapi.Q("eventTypes", st.eventType, "singleEvents", "true", "orderBy", "startTime", "timeMin", rng.min, "timeMax", rng.max,
		"maxResults", strconv.Itoa(ws.Clamp(a.MaxResults, 25, 1, 250)), "pageToken", a.PageToken, "timeZone", a.Timezone,
		"fields", "nextPageToken,timeZone,items("+statusFields(st)+")")
	var out struct {
		Items         []event `json:"items"`
		NextPageToken string  `json:"nextPageToken"`
		TimeZone      string  `json:"timeZone"`
	}
	if err := s.API.Get(ctx, gapi.Calendar, eventsPath(cal), q, &out); err != nil {
		return nil, err
	}
	zone := firstNonEmpty(a.Timezone, out.TimeZone)
	events := make([]map[string]any, 0, len(out.Items))
	for i := range out.Items {
		events = append(events, statusView(st, &out.Items[i], zone))
	}
	res := map[string]any{"calendar_id": cal, "event_type": st.eventType, "time_zone": zone, "time_min": rng.min, "events": events, "count": len(events)}
	if rng.max != "" {
		res["time_max"] = rng.max
	}
	if out.NextPageToken != "" {
		res["next_page_token"] = out.NextPageToken
	}
	return res, nil
}

func statusFields(st statusType) string {
	f := "id,summary,start,end,status,htmlLink,eventType,recurrence,recurringEventId," + st.props
	if st.focus {
		f += ",description"
	}
	return f
}

// statusView is an event's compact view plus its status properties.
func statusView(st statusType, e *event, zone string) map[string]any {
	m := e.view(viewOpts{zone: zone})
	delete(m, "event_type")
	p := e.OutOfOfficeProperties
	if st.focus {
		p = e.FocusTimeProperties
		if e.Description != "" {
			m["description"] = descriptionText(e.Description)
		}
	}
	if p != nil {
		for k, v := range p.view() {
			m[k] = v
		}
	}
	return m
}

package calendar

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

type manageEventArgs struct {
	Action                  string         `json:"action"`
	CalendarID              string         `json:"calendar_id"`
	EventID                 string         `json:"event_id"`
	Summary                 *string        `json:"summary"`
	StartTime               string         `json:"start_time"`
	EndTime                 string         `json:"end_time"`
	Timezone                string         `json:"timezone"`
	StartTimezone           string         `json:"start_timezone"`
	EndTimezone             string         `json:"end_timezone"`
	Description             *string        `json:"description"`
	Location                *string        `json:"location"`
	Attendees               *attendeeList  `json:"attendees"`
	AddGoogleMeet           *bool          `json:"add_google_meet"`
	ConferenceProvider      string         `json:"conference_provider"`
	ConferenceURI           string         `json:"conference_uri"`
	ConferencePasscode      string         `json:"conference_passcode"`
	ConferenceID            string         `json:"conference_id"`
	ConferenceData          ws.JSONArg     `json:"conference_data"`
	Reminders               ws.JSONArg     `json:"reminders"`
	UseDefaultReminders     *bool          `json:"use_default_reminders"`
	Transparency            string         `json:"transparency"`
	Visibility              string         `json:"visibility"`
	ColorID                 string         `json:"color_id"`
	Recurrence              *lineList      `json:"recurrence"`
	GuestsCanModify         *bool          `json:"guests_can_modify"`
	GuestsCanInviteOthers   *bool          `json:"guests_can_invite_others"`
	GuestsCanSeeOtherGuests *bool          `json:"guests_can_see_other_guests"`
	Attachments             *ws.StringList `json:"attachments"`
	Response                string         `json:"response"`
	RSVPComment             *string        `json:"rsvp_comment"`
	DestinationCalendarID   string         `json:"destination_calendar_id"`
	ThisAndFollowing        bool           `json:"this_and_following"`
	SendUpdates             string         `json:"send_updates"`
}

// lineList is a list of RFC 5545 recurrence lines: a JSON array, or one string
// with one line per row (commas belong to the rules, e.g. BYDAY=MO,WE).
type lineList []string

func (l *lineList) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		one = strings.TrimSpace(one)
		if strings.HasPrefix(one, "[") {
			var many []string
			if json.Unmarshal([]byte(one), &many) == nil {
				*l = many
				return nil
			}
		}
		*l = lineList{}
		for _, line := range strings.Split(one, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				*l = append(*l, line)
			}
		}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return mcp.UserErr("recurrence must be a list of strings like \"RRULE:FREQ=WEEKLY;COUNT=10\"")
	}
	*l = many
	return nil
}

// normalize checks each line and adds a missing "RRULE:" to bare rules.
func (l lineList) normalize(name string) ([]string, error) {
	out := make([]string, 0, len(l))
	for _, line := range l {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		up := strings.ToUpper(line)
		if strings.HasPrefix(up, "FREQ=") {
			line, up = "RRULE:"+line, "RRULE:"+up
		}
		ok := false
		for _, p := range []string{"RRULE:", "EXRULE:", "RDATE", "EXDATE"} {
			if strings.HasPrefix(up, p) {
				ok = true
			}
		}
		if !ok {
			return nil, mcp.UserErr("%s line %q must start with RRULE:, EXRULE:, RDATE or EXDATE (e.g. RRULE:FREQ=WEEKLY;BYDAY=MO;COUNT=10)", name, line)
		}
		out = append(out, line)
	}
	return out, nil
}

// attendeeList accepts email strings, attendee objects, or one string of
// comma-separated emails.
type attendeeList []map[string]any

func (l *attendeeList) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		one = strings.TrimSpace(one)
		if strings.HasPrefix(one, "[") {
			return l.UnmarshalJSON([]byte(one))
		}
		*l = attendeeList{}
		for _, e := range strings.FieldsFunc(one, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
			if e = strings.TrimSpace(e); e != "" {
				*l = append(*l, map[string]any{"email": e})
			}
		}
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(b, &items); err != nil {
		return mcp.UserErr("attendees must be a list of email addresses or {\"email\": ...} objects")
	}
	*l = attendeeList{}
	for _, it := range items {
		var email string
		if json.Unmarshal(it, &email) == nil {
			*l = append(*l, map[string]any{"email": strings.TrimSpace(email)})
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(it, &obj); err != nil || obj == nil {
			return mcp.UserErr("each attendee must be an email address or an object with an \"email\" key")
		}
		*l = append(*l, obj)
	}
	return nil
}

var attendeeKeys = map[string]string{
	"email": "email", "displayName": "displayName", "display_name": "displayName", "optional": "optional",
	"responseStatus": "responseStatus", "response_status": "responseStatus", "comment": "comment",
	"additionalGuests": "additionalGuests", "additional_guests": "additionalGuests", "resource": "resource",
}

// normalize validates the attendees and maps snake_case keys to the API's.
func (l attendeeList) normalize() ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(l))
	for _, a := range l {
		m := map[string]any{}
		for k, v := range a {
			key, ok := attendeeKeys[k]
			if !ok {
				return nil, mcp.UserErr("unknown attendee field %q (use email, optional, responseStatus, displayName, comment, additionalGuests)", k)
			}
			m[key] = v
		}
		email, _ := m["email"].(string)
		email = strings.TrimSpace(email)
		if email == "" || !strings.Contains(email, "@") || strings.ContainsAny(email, " <>") {
			return nil, mcp.UserErr("attendee %q is not an email address", email)
		}
		m["email"] = email
		if rs, ok := m["responseStatus"]; ok {
			s, _ := rs.(string)
			if err := ws.OneOf("attendee responseStatus", s, "needsAction", "declined", "tentative", "accepted"); err != nil {
				return nil, err
			}
		}
		out = append(out, m)
	}
	return out, nil
}

var eventColors = []struct{ name, id string }{
	{"lavender", "1"}, {"sage", "2"}, {"grape", "3"}, {"flamingo", "4"}, {"banana", "5"}, {"tangerine", "6"},
	{"peacock", "7"}, {"graphite", "8"}, {"blueberry", "9"}, {"basil", "10"}, {"tomato", "11"},
}

// colorID resolves an event color name or ID ("tomato" or "11").
func colorID(v string) (string, error) {
	n := strings.ToLower(strings.TrimSpace(v))
	var opts []string
	for _, c := range eventColors {
		if n == c.name || n == c.id {
			return c.id, nil
		}
		opts = append(opts, c.name+" ("+c.id+")")
	}
	return "", mcp.UserErr("color_id %q must be one of %s", v, strings.Join(opts, ", "))
}

// parseReminders validates custom reminders (at most 5).
func parseReminders(raw ws.JSONArg) ([]reminder, error) {
	var list []struct {
		Method  string   `json:"method"`
		Minutes *float64 `json:"minutes"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, mcp.UserErr("reminders must be a list like [{\"method\":\"popup\",\"minutes\":30}]")
	}
	if len(list) > 5 {
		return nil, mcp.UserErr("at most 5 reminders are allowed (got %d)", len(list))
	}
	out := make([]reminder, 0, len(list))
	for _, r := range list {
		m := strings.ToLower(strings.TrimSpace(r.Method))
		if m != "popup" && m != "email" {
			return nil, mcp.UserErr("reminder method must be popup or email (got %q)", r.Method)
		}
		if r.Minutes == nil || *r.Minutes != float64(int(*r.Minutes)) || *r.Minutes < 0 || *r.Minutes > 40320 {
			return nil, mcp.UserErr("reminder minutes must be a whole number from 0 to 40320 (4 weeks)")
		}
		out = append(out, reminder{Method: m, Minutes: int(*r.Minutes)})
	}
	return out, nil
}

var conferenceNames = map[string]string{"zoom": "Zoom Meeting", "webex": "Webex", "teams": "Microsoft Teams", "microsoft teams": "Microsoft Teams"}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	return hex.EncodeToString(b)
}

// conference resolves add_google_meet, the conference_* helpers and the raw
// conference_data into a conferenceData value. set is false when nothing
// changes; a nil value with set removes the conference (update).
func (a *manageEventArgs) conference(create bool) (value any, set bool, err error) {
	helper := a.ConferenceProvider != "" || a.ConferenceURI != "" || a.ConferencePasscode != "" || a.ConferenceID != ""
	raw := !a.ConferenceData.Empty()
	meet := a.AddGoogleMeet != nil && *a.AddGoogleMeet
	if raw && helper {
		return nil, false, mcp.UserErr("give either conference_data or the conference_provider/conference_uri helpers, not both")
	}
	if (raw || helper) && meet {
		return nil, false, mcp.UserErr("choose either add_google_meet or a third-party conference, not both")
	}
	switch {
	case helper:
		provider, uri := strings.TrimSpace(a.ConferenceProvider), strings.TrimSpace(a.ConferenceURI)
		if provider == "" || uri == "" {
			return nil, false, mcp.UserErr("conference_provider and conference_uri are both needed for a third-party conference")
		}
		if !strings.HasPrefix(uri, "https://") && !strings.HasPrefix(uri, "http://") {
			return nil, false, mcp.UserErr("conference_uri must be a link (https://...)")
		}
		name := conferenceNames[strings.ToLower(provider)]
		if name == "" {
			name = provider
		}
		ep := map[string]any{"entryPointType": "video", "uri": uri, "label": name}
		if a.ConferencePasscode != "" {
			ep["passcode"] = a.ConferencePasscode
		}
		cd := map[string]any{"conferenceSolution": map[string]any{"key": map[string]any{"type": "addOn"}, "name": name}, "entryPoints": []any{ep}}
		if a.ConferenceID != "" {
			cd["conferenceId"] = a.ConferenceID
		}
		return cd, true, nil
	case raw:
		var cd map[string]any
		if err := a.ConferenceData.Decode(&cd); err != nil || cd == nil {
			return nil, false, mcp.UserErr("conference_data must be a Calendar conferenceData object")
		}
		return cd, true, nil
	case meet:
		return map[string]any{"createRequest": map[string]any{
			"requestId": randomHex(16), "conferenceSolutionKey": map[string]any{"type": "hangoutsMeet"},
		}}, true, nil
	case a.AddGoogleMeet != nil && !create:
		return nil, true, nil
	}
	return nil, false, nil
}

// attachmentEntries turns Drive IDs or links into Calendar attachments, with
// titles and types looked up in Drive (one batched round trip).
func (s *Service) attachmentEntries(ctx context.Context, refs []string) ([]map[string]any, error) {
	if len(refs) > 25 {
		return nil, mcp.UserErr("an event can have at most 25 attachments (got %d)", len(refs))
	}
	out := make([]map[string]any, 0, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	ids := make([]string, len(refs))
	reqs := make([]*gapi.Request, len(refs))
	for i, r := range refs {
		ids[i] = ws.IDFromURL(r)
		if err := ws.CheckID("attachment", ids[i]); err != nil {
			return nil, err
		}
		reqs[i] = &gapi.Request{API: gapi.Drive, Method: "GET", Path: gapi.Path("/files/%s", ids[i]),
			Query: gapi.Q("fields", "id,name,mimeType,webViewLink", "supportsAllDrives", "true")}
	}
	resps, err := s.API.Batch(ctx, true, reqs...)
	if err != nil {
		return nil, err
	}
	for i, resp := range resps {
		entry := map[string]any{"fileUrl": "https://drive.google.com/open?id=" + ids[i], "title": "Drive attachment",
			"mimeType": "application/vnd.google-apps.drive-sdk"}
		if err := resp.Err(); err != nil {
			if gapi.IsNotFound(err) {
				return nil, mcp.UserErr("Drive file %q was not found (or is not shared with the user)", ids[i])
			}
			// Other failures (e.g. no Drive scope) keep a generic title.
			s.Log.Warn("calendar: attachment lookup failed", "file_id", ids[i], "err", err)
		} else {
			var f ws.File
			if err := resp.Decode(&f); err == nil {
				if f.Name != "" {
					entry["title"] = f.Name
				}
				if f.MimeType != "" {
					entry["mimeType"] = f.MimeType
				}
				if f.WebViewLink != "" {
					entry["fileUrl"] = f.WebViewLink
				}
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

// eventBody builds the insert (create) or patch (update) body from the
// arguments. note explains an adjustment made to the input.
func (s *Service) eventBody(ctx context.Context, cal string, a *manageEventArgs, create bool) (body map[string]any, q url.Values, note string, err error) {
	body, q = map[string]any{}, url.Values{}
	if a.Summary != nil && (!create || *a.Summary != "") {
		body["summary"] = *a.Summary
	}
	if a.Description != nil && (!create || *a.Description != "") {
		body["description"] = *a.Description
	}
	if a.Location != nil && (!create || *a.Location != "") {
		body["location"] = *a.Location
	}

	var recurrence []string
	if a.Recurrence != nil {
		if recurrence, err = a.Recurrence.normalize("recurrence"); err != nil {
			return nil, nil, "", err
		}
		body["recurrence"] = recurrence
	}

	start, err := optTime("start_time", a.StartTime)
	if err != nil {
		return nil, nil, "", err
	}
	end, err := optTime("end_time", a.EndTime)
	if err != nil {
		return nil, nil, "", err
	}
	if start == nil && end == nil && (a.Timezone != "" || a.StartTimezone != "" || a.EndTimezone != "") {
		return nil, nil, "", mcp.UserErr("timezone only applies together with start_time/end_time; give the times too")
	}
	zones := s.resolver(ctx, cal, a.Timezone)
	need := func(t *timeArg) bool {
		return t.kind == kindLocal || (t.kind == kindInstant && len(recurrence) > 0)
	}
	var startZone, endZone string
	var startLoc, endLoc *time.Location
	if start != nil {
		if startZone, startLoc, err = zones.pick(a.StartTimezone, need(start)); err != nil {
			return nil, nil, "", err
		}
	}
	if end != nil {
		if endZone, endLoc, err = zones.pick(a.EndTimezone, need(end)); err != nil {
			return nil, nil, "", err
		}
	}
	if start != nil && end != nil {
		var adj timeArg
		if adj, note, err = checkSpan(*start, *end, startLoc, endLoc); err != nil {
			return nil, nil, "", err
		}
		end = &adj
	}
	boundary := eventBoundary
	if !create {
		boundary = patchBoundary
	}
	if start != nil {
		body["start"] = boundary(*start, startZone, startLoc)
	}
	if end != nil {
		body["end"] = boundary(*end, endZone, endLoc)
	}

	if a.Attendees != nil {
		atts, err := a.Attendees.normalize()
		if err != nil {
			return nil, nil, "", err
		}
		if !create || len(atts) > 0 {
			body["attendees"] = atts
		}
	}
	if a.ColorID != "" {
		id, err := colorID(a.ColorID)
		if err != nil {
			return nil, nil, "", err
		}
		body["colorId"] = id
	}

	switch {
	case !a.Reminders.Empty():
		if a.UseDefaultReminders != nil && *a.UseDefaultReminders {
			return nil, nil, "", mcp.UserErr("custom reminders replace the calendar's defaults: drop use_default_reminders or set it to false")
		}
		rs, err := parseReminders(a.Reminders)
		if err != nil {
			return nil, nil, "", err
		}
		body["reminders"] = map[string]any{"useDefault": false, "overrides": rs}
	case a.UseDefaultReminders != nil:
		r := map[string]any{"useDefault": *a.UseDefaultReminders}
		if *a.UseDefaultReminders && !create {
			r["overrides"] = nil // PATCH merges; drop custom reminders
		}
		body["reminders"] = r
	}

	if a.Transparency != "" {
		if err := ws.OneOf("transparency", a.Transparency, "opaque", "transparent"); err != nil {
			return nil, nil, "", err
		}
		body["transparency"] = a.Transparency
	}
	if a.Visibility != "" {
		if err := ws.OneOf("visibility", a.Visibility, "default", "public", "private", "confidential"); err != nil {
			return nil, nil, "", err
		}
		body["visibility"] = a.Visibility
	}
	for k, v := range map[string]*bool{"guestsCanModify": a.GuestsCanModify, "guestsCanInviteOthers": a.GuestsCanInviteOthers,
		"guestsCanSeeOtherGuests": a.GuestsCanSeeOtherGuests} {
		if v != nil {
			body[k] = *v
		}
	}

	cd, cdSet, err := a.conference(create)
	if err != nil {
		return nil, nil, "", err
	}
	if cdSet {
		body["conferenceData"] = cd
	}
	if cdSet || !create {
		q.Set("conferenceDataVersion", "1")
	}

	if a.Attachments != nil {
		entries, err := s.attachmentEntries(ctx, *a.Attachments)
		if err != nil {
			return nil, nil, "", err
		}
		if !create || len(entries) > 0 {
			body["attachments"] = entries
			q.Set("supportsAttachments", "true")
		}
	}
	return body, q, note, nil
}

// ---------------------------------------------------------------------------

func (s *Service) manageEvent(ctx context.Context, a manageEventArgs) (any, error) {
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if err := ws.OneOf("action", action, "create", "update", "delete", "move", "rsvp"); err != nil {
		return nil, err
	}
	cal, err := calendarIDArg("calendar_id", a.CalendarID)
	if err != nil {
		return nil, err
	}
	if a.SendUpdates != "" {
		if err := ws.OneOf("send_updates", a.SendUpdates, "all", "externalOnly", "none"); err != nil {
			return nil, err
		}
	}
	if a.ThisAndFollowing && action != "update" {
		return nil, mcp.UserErr("this_and_following only applies to action update")
	}
	sendUpdates := a.SendUpdates
	if sendUpdates == "" {
		sendUpdates = "all"
		if action == "move" {
			sendUpdates = "none"
		}
	}
	var id string
	if action != "create" {
		if cal, id, err = s.eventTarget(ctx, a.CalendarID, a.EventID); err != nil {
			return nil, err
		}
	}
	switch action {
	case "create":
		return s.createEvent(ctx, cal, &a, sendUpdates)
	case "update":
		return s.updateEvent(ctx, cal, id, &a, sendUpdates)
	case "delete":
		if err := s.API.Delete(ctx, gapi.Calendar, eventPath(cal, id), gapi.Q("sendUpdates", sendUpdates)); err != nil {
			return nil, notFound(err, cal, id)
		}
		return map[string]any{"deleted": true, "calendar_id": cal, "event_id": id, "send_updates": sendUpdates}, nil
	case "move":
		if err := ws.Need("destination_calendar_id", a.DestinationCalendarID); err != nil {
			return nil, err
		}
		dest, err := calendarIDArg("destination_calendar_id", a.DestinationCalendarID)
		if err != nil {
			return nil, err
		}
		var e event
		q := gapi.Q("destination", dest, "sendUpdates", sendUpdates, "fields", eventFields(false, false))
		if err := s.API.Post(ctx, gapi.Calendar, eventPath(cal, id)+"/move", q, nil, &e); err != nil {
			return nil, notFound(err, cal, id)
		}
		return map[string]any{"moved": true, "from_calendar_id": cal, "to_calendar_id": dest, "event": e.view(viewOpts{attendeeMax: attendeeMax})}, nil
	}
	return s.rsvp(ctx, cal, id, &a, sendUpdates)
}

// notFound explains a 404/410 for an event; other errors pass through.
func notFound(err error, cal, id string) error {
	if st := gapi.StatusOf(err); st == 404 || st == 410 {
		return mcp.UserErr("event %q was not found in calendar %q (it may already be deleted, or it is on another calendar); use get_events to find it", id, cal)
	}
	return err
}

func (s *Service) createEvent(ctx context.Context, cal string, a *manageEventArgs, sendUpdates string) (any, error) {
	if a.Summary == nil || strings.TrimSpace(*a.Summary) == "" {
		return nil, mcp.UserErr("summary is required to create an event")
	}
	if err := ws.Need("start_time", a.StartTime, "end_time", a.EndTime); err != nil {
		return nil, err
	}
	body, q, note, err := s.eventBody(ctx, cal, a, true)
	if err != nil {
		return nil, err
	}
	q.Set("sendUpdates", sendUpdates)
	q.Set("fields", eventFields(false, true))
	var e event
	if err := s.API.Post(ctx, gapi.Calendar, eventsPath(cal), q, body, &e); err != nil {
		return nil, err
	}
	res := map[string]any{"created": true, "calendar_id": cal, "event": writeView(&e)}
	if note != "" {
		res["note"] = note
	}
	return res, nil
}

func (s *Service) updateEvent(ctx context.Context, cal, id string, a *manageEventArgs, sendUpdates string) (any, error) {
	body, q, note, err := s.eventBody(ctx, cal, a, false)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, mcp.UserErr("give at least one field to change (summary, start_time, end_time, description, location, attendees, ...)")
	}
	q.Set("sendUpdates", sendUpdates)
	if a.ThisAndFollowing {
		return s.splitSeries(ctx, cal, id, body, sendUpdates, note)
	}
	q.Set("fields", eventFields(false, true))
	var e event
	if err := s.API.Patch(ctx, gapi.Calendar, eventPath(cal, id), q, body, &e); err != nil {
		return nil, notFound(err, cal, id)
	}
	res := map[string]any{"updated": true, "calendar_id": cal, "event": writeView(&e)}
	if a.AddGoogleMeet != nil && !*a.AddGoogleMeet {
		res["google_meet_removed"] = true
	}
	if note != "" {
		res["note"] = note
	}
	return res, nil
}

// writeView describes a saved event, with its duration so the caller can
// check the times landed as intended.
func writeView(e *event) map[string]any {
	m := e.view(viewOpts{attachments: true, attendeeMax: attendeeMax})
	if e.Start != nil && e.End != nil && e.Start.DateTime != "" && e.End.DateTime != "" {
		st, err1 := time.Parse(time.RFC3339, e.Start.DateTime)
		en, err2 := time.Parse(time.RFC3339, e.End.DateTime)
		if err1 == nil && err2 == nil {
			m["duration_minutes"] = int(en.Sub(st).Minutes())
		}
	}
	return m
}

func (s *Service) rsvp(ctx context.Context, cal, id string, a *manageEventArgs, sendUpdates string) (any, error) {
	if err := ws.Need("response", a.Response); err != nil {
		return nil, err
	}
	if err := ws.OneOf("response", a.Response, "accepted", "declined", "tentative", "needsAction"); err != nil {
		return nil, err
	}
	var ev struct {
		Summary   string           `json:"summary"`
		Organizer *person          `json:"organizer"`
		Attendees []map[string]any `json:"attendees"`
	}
	// maxAttendees=1: with more guests than that Google returns only the
	// user's own entry, which is all an RSVP needs.
	q := gapi.Q("fields", "summary,organizer(email,self),attendees", "maxAttendees", "1")
	if err := s.API.Get(ctx, gapi.Calendar, eventPath(cal, id), q, &ev); err != nil {
		return nil, notFound(err, cal, id)
	}
	if ev.Organizer != nil && ev.Organizer.Self {
		return nil, mcp.UserErr("you organize %q, so there is no invitation to answer", ev.Summary)
	}
	var me map[string]any
	for _, at := range ev.Attendees {
		if self, _ := at["self"].(bool); self {
			me = at
			break
		}
	}
	if me == nil {
		return nil, mcp.UserErr("the user is not on the guest list of %q, so there is nothing to RSVP to", ev.Summary)
	}
	// attendeesOmitted with only the user's own entry updates just that
	// response: the other guests are left alone, so a guest added meanwhile is
	// not dropped (a plain PATCH of attendees replaces the whole list).
	delete(me, "self")
	delete(me, "organizer")
	me["responseStatus"] = a.Response
	if a.RSVPComment != nil {
		me["comment"] = *a.RSVPComment
	}
	var e event
	q = gapi.Q("sendUpdates", sendUpdates, "maxAttendees", "1", "fields", "id,summary,htmlLink,attendees(email,responseStatus,self,comment)")
	body := map[string]any{"attendeesOmitted": true, "attendees": []any{me}}
	if err := s.API.Patch(ctx, gapi.Calendar, eventPath(cal, id), q, body, &e); err != nil {
		return nil, notFound(err, cal, id)
	}
	res := map[string]any{"ok": true, "action": "rsvp", "event_id": id, "summary": e.Summary, "response": a.Response}
	if me := e.self(); me != nil {
		res["response"] = me.ResponseStatus
		if me.Comment != "" {
			res["comment"] = me.Comment
		}
	}
	if e.HTMLLink != "" {
		res["url"] = e.HTMLLink
	}
	return res, nil
}

func remarshal(in, out any) error {
	if in == nil {
		return nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// stripNulls removes nil values (PATCH-only "clear" markers) recursively.
func stripNulls(m map[string]any) {
	for k, v := range m {
		switch x := v.(type) {
		case nil:
			delete(m, k)
		case map[string]any:
			stripNulls(x)
		}
	}
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func errText(err error) string {
	if u, ok := err.(mcp.UserFacingError); ok {
		return u.UserFacing()
	}
	return err.Error()
}

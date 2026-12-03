package calendar

import (
	"context"
	"encoding/base64"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/convert"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

// ---------------------------------------------------------------------------
// Calendar API resources (only the fields the tools use)

type eventTime struct {
	Date     string `json:"date,omitempty"`
	DateTime string `json:"dateTime,omitempty"`
	TimeZone string `json:"timeZone,omitempty"`
}

type person struct {
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	Self        bool   `json:"self,omitempty"`
}

type attendee struct {
	Email            string `json:"email,omitempty"`
	DisplayName      string `json:"displayName,omitempty"`
	ResponseStatus   string `json:"responseStatus,omitempty"`
	Optional         bool   `json:"optional,omitempty"`
	Organizer        bool   `json:"organizer,omitempty"`
	Self             bool   `json:"self,omitempty"`
	Resource         bool   `json:"resource,omitempty"`
	Comment          string `json:"comment,omitempty"`
	AdditionalGuests int    `json:"additionalGuests,omitempty"`
}

type entryPoint struct {
	EntryPointType string `json:"entryPointType,omitempty"`
	URI            string `json:"uri,omitempty"`
	Label          string `json:"label,omitempty"`
	Pin            string `json:"pin,omitempty"`
	Passcode       string `json:"passcode,omitempty"`
	MeetingCode    string `json:"meetingCode,omitempty"`
	AccessCode     string `json:"accessCode,omitempty"`
}

type conferenceData struct {
	ConferenceID       string       `json:"conferenceId,omitempty"`
	EntryPoints        []entryPoint `json:"entryPoints,omitempty"`
	ConferenceSolution *struct {
		Name string `json:"name,omitempty"`
	} `json:"conferenceSolution,omitempty"`
	CreateRequest *struct {
		Status *struct {
			StatusCode string `json:"statusCode,omitempty"`
		} `json:"status,omitempty"`
	} `json:"createRequest,omitempty"`
}

type attachment struct {
	FileID   string `json:"fileId,omitempty"`
	FileURL  string `json:"fileUrl,omitempty"`
	Title    string `json:"title,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type reminder struct {
	Method  string `json:"method"`
	Minutes int    `json:"minutes"`
}

type event struct {
	ID                      string          `json:"id"`
	Summary                 string          `json:"summary,omitempty"`
	Description             string          `json:"description,omitempty"`
	Location                string          `json:"location,omitempty"`
	Status                  string          `json:"status,omitempty"`
	HTMLLink                string          `json:"htmlLink,omitempty"`
	HangoutLink             string          `json:"hangoutLink,omitempty"`
	ColorID                 string          `json:"colorId,omitempty"`
	Visibility              string          `json:"visibility,omitempty"`
	Transparency            string          `json:"transparency,omitempty"`
	EventType               string          `json:"eventType,omitempty"`
	RecurringEventID        string          `json:"recurringEventId,omitempty"`
	Created                 string          `json:"created,omitempty"`
	Updated                 string          `json:"updated,omitempty"`
	Start                   *eventTime      `json:"start,omitempty"`
	End                     *eventTime      `json:"end,omitempty"`
	OriginalStartTime       *eventTime      `json:"originalStartTime,omitempty"`
	Organizer               *person         `json:"organizer,omitempty"`
	Creator                 *person         `json:"creator,omitempty"`
	Attendees               []attendee      `json:"attendees,omitempty"`
	AttendeesOmitted        bool            `json:"attendeesOmitted,omitempty"`
	Recurrence              []string        `json:"recurrence,omitempty"`
	ConferenceData          *conferenceData `json:"conferenceData,omitempty"`
	Attachments             []attachment    `json:"attachments,omitempty"`
	GuestsCanModify         *bool           `json:"guestsCanModify,omitempty"`
	GuestsCanInviteOthers   *bool           `json:"guestsCanInviteOthers,omitempty"`
	GuestsCanSeeOtherGuests *bool           `json:"guestsCanSeeOtherGuests,omitempty"`
	Reminders               *struct {
		UseDefault bool       `json:"useDefault"`
		Overrides  []reminder `json:"overrides,omitempty"`
	} `json:"reminders,omitempty"`
	OutOfOfficeProperties *statusProps   `json:"outOfOfficeProperties,omitempty"`
	FocusTimeProperties   *statusProps   `json:"focusTimeProperties,omitempty"`
	WorkingLocation       map[string]any `json:"workingLocationProperties,omitempty"`
}

type statusProps struct {
	AutoDeclineMode string `json:"autoDeclineMode,omitempty"`
	DeclineMessage  string `json:"declineMessage,omitempty"`
	ChatStatus      string `json:"chatStatus,omitempty"`
}

// Field lists for the events API (fields= keeps responses small).
const (
	fieldsBase = "id,summary,start,end,location,organizer(email,displayName,self),hangoutLink,recurrence,recurringEventId," +
		"originalStartTime,status,htmlLink,eventType"
	fieldsAttendees       = "attendees(email,displayName,responseStatus,optional,organizer,self,resource)"
	fieldsAttendeesDetail = "attendees(email,displayName,responseStatus,optional,organizer,self,resource,comment,additionalGuests),attendeesOmitted"
	fieldsConferenceLink  = "conferenceData(entryPoints(entryPointType,uri))"
	fieldsConference      = "conferenceData(conferenceId,conferenceSolution(name),entryPoints(entryPointType,uri,label,pin,passcode,meetingCode,accessCode),createRequest(status))"
	fieldsAttachments     = "attachments(fileId,fileUrl,title,mimeType)"
	fieldsDetail          = "description,reminders,creator(email,displayName,self),colorId,visibility,transparency,guestsCanModify," +
		"guestsCanInviteOthers,guestsCanSeeOtherGuests,created,updated,outOfOfficeProperties,focusTimeProperties,workingLocationProperties"
)

// eventFields returns the event field list for the requested detail.
func eventFields(detailed, attachments bool) string {
	if detailed {
		return strings.Join([]string{fieldsBase, fieldsAttendeesDetail, fieldsConference, fieldsAttachments, fieldsDetail}, ",")
	}
	f := []string{fieldsBase, fieldsAttendees, fieldsConferenceLink}
	if attachments {
		f = append(f, fieldsAttachments)
	}
	return strings.Join(f, ",")
}

// ---------------------------------------------------------------------------
// Output

type viewOpts struct {
	detailed    bool
	attachments bool
	zone        string // zone the listing's times are expressed in
	descMax     int    // description characters (detailed)
	attendeeMax int    // attendees listed in compact output
}

func personText(p *person) string {
	if p == nil {
		return ""
	}
	name, email := strings.TrimSpace(p.DisplayName), strings.TrimSpace(p.Email)
	switch {
	case name != "" && email != "":
		return name + " <" + email + ">"
	case email != "":
		return email
	}
	return name
}

// weekday returns the weekday of a boundary in its own offset (or date).
func weekday(t *eventTime) string {
	if t == nil {
		return ""
	}
	if t.Date != "" {
		if d, err := time.Parse("2006-01-02", t.Date); err == nil {
			return d.Weekday().String()
		}
		return ""
	}
	if d, err := time.Parse(time.RFC3339, t.DateTime); err == nil {
		return d.Weekday().String()
	}
	return ""
}

// meetLink is the video link of the event's conference (Meet or add-on).
func (e *event) meetLink() string {
	if e.ConferenceData != nil {
		for _, ep := range e.ConferenceData.EntryPoints {
			if ep.EntryPointType == "video" && ep.URI != "" {
				return ep.URI
			}
		}
	}
	return e.HangoutLink
}

func (e *event) self() *attendee {
	for i := range e.Attendees {
		if e.Attendees[i].Self {
			return &e.Attendees[i]
		}
	}
	return nil
}

// view is the compact (or detailed) description of an event for tool output.
func (e *event) view(o viewOpts) map[string]any {
	m := map[string]any{"event_id": e.ID, "summary": e.Summary}
	start := e.Start
	if start == nil && e.Status == "cancelled" {
		start = e.OriginalStartTime // tombstone of a cancelled occurrence
	}
	if start != nil {
		if start.Date != "" {
			m["start"], m["all_day"] = start.Date, true
			if e.End != nil && e.End.Date != "" {
				m["end"] = e.End.Date
				s, err1 := time.Parse("2006-01-02", start.Date)
				en, err2 := time.Parse("2006-01-02", e.End.Date)
				if err1 == nil && err2 == nil {
					days := int(en.Sub(s).Hours()/24 + 0.5)
					m["days"] = days
					if days > 1 {
						m["last_day"] = en.AddDate(0, 0, -1).Format("2006-01-02")
					}
				}
			}
		} else {
			m["start"] = start.DateTime
			if e.End != nil {
				m["end"] = e.End.DateTime
			}
			if start.TimeZone != "" && start.TimeZone != o.zone {
				m["time_zone"] = start.TimeZone
			}
			if e.End != nil && e.End.TimeZone != "" && e.End.TimeZone != start.TimeZone {
				m["end_time_zone"] = e.End.TimeZone
			}
		}
		if wd := weekday(start); wd != "" {
			m["weekday"] = wd
		}
	}
	if e.Location != "" {
		m["location"] = e.Location
	}
	if e.Organizer != nil {
		if e.Organizer.Self {
			m["organizer_is_me"] = true
		} else if t := personText(e.Organizer); t != "" {
			m["organizer"] = t
		}
	}
	if me := e.self(); me != nil && !(e.Organizer != nil && e.Organizer.Self) {
		m["my_response"] = me.ResponseStatus
	}
	if len(e.Attendees) > 0 {
		list := e.Attendees
		if !o.detailed && o.attendeeMax > 0 && len(list) > o.attendeeMax {
			m["attendees_not_shown"] = len(list) - o.attendeeMax
			list = list[:o.attendeeMax]
		}
		out := make([]map[string]any, 0, len(list))
		for _, a := range list {
			out = append(out, a.view(o.detailed))
		}
		m["attendees"] = out
	}
	if e.AttendeesOmitted {
		m["attendee_list_incomplete"] = true
	}
	if l := e.meetLink(); l != "" {
		m["meet_link"] = l
	}
	if len(e.Recurrence) > 0 {
		m["recurrence"] = e.Recurrence
	}
	if e.RecurringEventID != "" {
		m["recurring_event_id"] = e.RecurringEventID
	}
	if e.Status != "" && e.Status != "confirmed" {
		m["status"] = e.Status
	}
	if e.EventType != "" && e.EventType != "default" {
		m["event_type"] = e.EventType
	}
	if (o.attachments || o.detailed) && len(e.Attachments) > 0 {
		atts := make([]map[string]any, 0, len(e.Attachments))
		for _, a := range e.Attachments {
			atts = append(atts, map[string]any{"title": a.Title, "file_id": a.FileID, "url": a.FileURL, "mime_type": a.MimeType})
		}
		m["attachments"] = atts
	}
	if e.HTMLLink != "" {
		m["url"] = e.HTMLLink
	}
	if o.detailed {
		e.addDetails(m, o)
	}
	return m
}

func (a attendee) view(detailed bool) map[string]any {
	m := map[string]any{"email": a.Email, "response": a.ResponseStatus}
	if a.DisplayName != "" {
		m["name"] = a.DisplayName
	}
	if a.Optional {
		m["optional"] = true
	}
	if a.Organizer {
		m["organizer"] = true
	}
	if a.Self {
		m["self"] = true
	}
	if a.Resource {
		m["resource"] = true
	}
	if detailed {
		if c := strings.Join(strings.Fields(a.Comment), " "); c != "" {
			m["comment"] = c
		}
		if a.AdditionalGuests > 0 {
			m["additional_guests"] = a.AdditionalGuests
		}
	}
	return m
}

func (e *event) addDetails(m map[string]any, o viewOpts) {
	if e.Description != "" {
		d := descriptionText(e.Description)
		if o.descMax > 0 && utf8.RuneCountInString(d) > o.descMax {
			d = string([]rune(d)[:o.descMax]) + "…"
			m["description_truncated"] = true
		}
		m["description"] = d
	}
	if e.Reminders != nil {
		r := map[string]any{"use_default": e.Reminders.UseDefault}
		if !e.Reminders.UseDefault {
			r["overrides"] = e.Reminders.Overrides
			if e.Reminders.Overrides == nil {
				r["overrides"] = []reminder{}
			}
		}
		m["reminders"] = r
	}
	if cd := e.ConferenceData; cd != nil {
		c := map[string]any{}
		if cd.ConferenceSolution != nil && cd.ConferenceSolution.Name != "" {
			c["solution"] = cd.ConferenceSolution.Name
		}
		if cd.ConferenceID != "" {
			c["conference_id"] = cd.ConferenceID
		}
		var eps []map[string]any
		for _, ep := range cd.EntryPoints {
			x := map[string]any{"type": ep.EntryPointType, "uri": ep.URI}
			for k, v := range map[string]string{"label": ep.Label, "pin": ep.Pin, "passcode": ep.Passcode, "meeting_code": ep.MeetingCode, "access_code": ep.AccessCode} {
				if v != "" {
					x[k] = v
				}
			}
			eps = append(eps, x)
		}
		if len(eps) > 0 {
			c["entry_points"] = eps
		}
		if cd.CreateRequest != nil && cd.CreateRequest.Status != nil && cd.CreateRequest.Status.StatusCode != "" {
			c["create_status"] = cd.CreateRequest.Status.StatusCode
		}
		if len(c) > 0 {
			m["conference"] = c
		}
	}
	if t := personText(e.Creator); t != "" && (e.Organizer == nil || e.Creator.Email != e.Organizer.Email) {
		m["creator"] = t
	}
	if e.ColorID != "" {
		m["color_id"] = e.ColorID
	}
	if e.Visibility != "" && e.Visibility != "default" {
		m["visibility"] = e.Visibility
	}
	if e.Transparency == "transparent" {
		m["transparency"] = "transparent (shows as free)"
	}
	if e.GuestsCanModify != nil && *e.GuestsCanModify {
		m["guests_can_modify"] = true
	}
	if e.GuestsCanInviteOthers != nil && !*e.GuestsCanInviteOthers {
		m["guests_can_invite_others"] = false
	}
	if e.GuestsCanSeeOtherGuests != nil && !*e.GuestsCanSeeOtherGuests {
		m["guests_can_see_other_guests"] = false
	}
	if e.OriginalStartTime != nil && e.RecurringEventID != "" {
		ost := e.OriginalStartTime.DateTime
		if ost == "" {
			ost = e.OriginalStartTime.Date
		}
		m["original_start_time"] = ost
	}
	if p := e.OutOfOfficeProperties; p != nil {
		m["out_of_office"] = p.view()
	}
	if p := e.FocusTimeProperties; p != nil {
		m["focus_time"] = p.view()
	}
	if len(e.WorkingLocation) > 0 {
		m["working_location"] = e.WorkingLocation
	}
	if e.Created != "" {
		m["created"] = e.Created
	}
	if e.Updated != "" {
		m["updated"] = e.Updated
	}
}

func (p *statusProps) view() map[string]any {
	m := map[string]any{"auto_decline_mode": p.AutoDeclineMode}
	if p.DeclineMessage != "" {
		m["decline_message"] = p.DeclineMessage
	}
	if p.ChatStatus != "" {
		m["chat_status"] = p.ChatStatus
	}
	return m
}

var (
	reHTMLish = regexp.MustCompile(`(?i)<(br|p|div|a|b|i|u|span|ul|ol|li|strong|em|font|table|html)\b[^>]*>`)
	reAnchor  = regexp.MustCompile(`(?is)<a\b[^>]*?\bhref\s*=\s*["']([^"']+)["'][^>]*>(.*?)</a\s*>`)
)

// descriptionText turns an HTML event description into plain text, keeping
// link targets (meeting links usually live there).
func descriptionText(s string) string {
	if !reHTMLish.MatchString(s) {
		return strings.TrimSpace(s)
	}
	s = reAnchor.ReplaceAllStringFunc(s, func(a string) string {
		sub := reAnchor.FindStringSubmatch(a)
		href, text := sub[1], strings.TrimSpace(convert.HTMLToText(sub[2]))
		switch {
		case text == "" || text == href || strings.TrimPrefix(href, "mailto:") == text:
			return href
		}
		return text + " (" + href + ")"
	})
	return convert.HTMLToText(s)
}

// ---------------------------------------------------------------------------
// Argument helpers

// calendarIDArg accepts a calendar ID, an email address, "primary" (the
// default) or a calendar link with a src= parameter.
func calendarIDArg(name, v string) (string, error) {
	s := strings.TrimSpace(v)
	if s == "" {
		return "primary", nil
	}
	if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
		if u, err := url.Parse(s); err == nil {
			for _, k := range []string{"src", "cid"} {
				if id := u.Query().Get(k); id != "" && strings.Contains(id, "@") {
					s = id
					break
				}
			}
		}
	}
	if len(s) > 512 || strings.ContainsAny(s, "/? \t\n\\") {
		return "", mcp.UserErr("%s %q is not a calendar ID (use an ID from list_calendars, an email address or \"primary\")", name, v)
	}
	return s, nil
}

// eidDomains expands the shortened calendar domains Google writes into the
// eid of event links (personal Gmail, secondary/shared and Google-provided
// calendars); Workspace addresses are written out in full.
var eidDomains = map[string]string{"m": "gmail.com", "g": "group.calendar.google.com", "v": "group.v.calendar.google.com"}

// eventIDArg accepts an event ID or the event's Google Calendar link, whose
// eid parameter is base64 of "<eventId> <calendarId>". linkCal is the
// calendar named by a link ("" for a plain ID).
func eventIDArg(v string) (id, linkCal string, err error) {
	s := strings.TrimSpace(v)
	if s == "" {
		return "", "", mcp.UserErr("event_id is required")
	}
	if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
		if u, err := url.Parse(s); err == nil {
			if eid := u.Query().Get("eid"); eid != "" {
				for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
					if b, err := enc.DecodeString(eid); err == nil && utf8.Valid(b) {
						f := strings.Fields(string(b))
						if len(f) > 0 {
							s = f[0]
						}
						if len(f) > 1 {
							linkCal = f[1]
							if at := strings.LastIndex(linkCal, "@"); at > 0 && eidDomains[linkCal[at+1:]] != "" {
								linkCal = linkCal[:at+1] + eidDomains[linkCal[at+1:]]
							}
							if !strings.Contains(linkCal, "@") || len(linkCal) > 512 || strings.ContainsAny(linkCal, "/?\\") {
								linkCal = "" // not a calendar ID: fall back to calendar_id
							}
						}
						break
					}
				}
			}
		}
	}
	if len(s) > 1024 || strings.ContainsAny(s, "/?#% \t\n") {
		return "", "", mcp.UserErr("event_id %q is not a calendar event ID (use the event_id from get_events)", v)
	}
	return s, linkCal, nil
}

// eventTarget resolves calendar_id and event_id together. An event link names
// its calendar, which is used when calendar_id is not given; an explicit
// calendar_id that is a different calendar is refused, since the same event
// ID can exist (as another copy) on both.
func (s *Service) eventTarget(ctx context.Context, calArg, eventArg string) (cal, id string, err error) {
	if cal, err = calendarIDArg("calendar_id", calArg); err != nil {
		return "", "", err
	}
	id, linkCal, err := eventIDArg(eventArg)
	if err != nil || linkCal == "" {
		return cal, id, err
	}
	if strings.TrimSpace(calArg) == "" || strings.EqualFold(cal, linkCal) {
		return linkCal, id, nil
	}
	if cal == "primary" {
		var p struct {
			ID string `json:"id"`
		}
		if err := s.API.Get(ctx, gapi.Calendar, "/calendars/primary", gapi.Q("fields", "id"), &p); err != nil {
			return "", "", err
		}
		if strings.EqualFold(p.ID, linkCal) {
			return linkCal, id, nil
		}
	}
	return "", "", mcp.UserErr("the event link is for event %q on calendar %q, but calendar_id is %q: leave calendar_id out to use the link's calendar, "+
		"or pass event_id %q (the ID, not the link) together with calendar_id to use the copy of the event on that calendar", id, linkCal, cal, id)
}

func eventsPath(calendarID string) string { return gapi.Path("/calendars/%s/events", calendarID) }

func eventPath(calendarID, eventID string) string {
	return gapi.Path("/calendars/%s/events/%s", calendarID, eventID)
}

// ---------------------------------------------------------------------------
// get_events

type getEventsArgs struct {
	CalendarID         string `json:"calendar_id"`
	EventID            string `json:"event_id"`
	TimeMin            string `json:"time_min"`
	TimeMax            string `json:"time_max"`
	Timezone           string `json:"timezone"`
	MaxResults         int    `json:"max_results"`
	Query              string `json:"query"`
	Detailed           *bool  `json:"detailed"`
	IncludeAttachments bool   `json:"include_attachments"`
	SingleEvents       *bool  `json:"single_events"`
	PageToken          string `json:"page_token"`
}

const (
	listDescMax   = 1500
	singleDescMax = 20000
	attendeeMax   = 25
)

func (s *Service) getEvents(ctx context.Context, a getEventsArgs) (any, error) {
	cal, err := calendarIDArg("calendar_id", a.CalendarID)
	if err != nil {
		return nil, err
	}
	if a.Timezone != "" {
		if _, err := loadZone(a.Timezone); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(a.EventID) != "" {
		cal, id, err := s.eventTarget(ctx, a.CalendarID, a.EventID)
		if err != nil {
			return nil, err
		}
		return s.getOneEvent(ctx, cal, id, a)
	}
	single := a.SingleEvents == nil || *a.SingleEvents
	detailed := a.Detailed != nil && *a.Detailed
	rng, err := s.listRange(ctx, cal, a.Timezone, a.TimeMin, a.TimeMax, single)
	if err != nil {
		return nil, err
	}
	if a.PageToken != "" && single && strings.TrimSpace(a.TimeMin) == "" {
		return nil, mcp.UserErr("page_token needs time_min: pass the time_min returned with next_page_token so the range stays the same")
	}
	q := gapi.Q("timeMin", rng.min, "timeMax", rng.max, "q", strings.TrimSpace(a.Query), "pageToken", a.PageToken, "timeZone", a.Timezone,
		"maxResults", strconv.Itoa(ws.Clamp(a.MaxResults, 25, 1, 250)), "singleEvents", strconv.FormatBool(single),
		"fields", "nextPageToken,timeZone,items("+eventFields(detailed, a.IncludeAttachments)+")")
	if single {
		q.Set("orderBy", "startTime")
	}
	var out struct {
		Items         []event `json:"items"`
		NextPageToken string  `json:"nextPageToken"`
		TimeZone      string  `json:"timeZone"`
	}
	if err := s.API.Get(ctx, gapi.Calendar, eventsPath(cal), q, &out); err != nil {
		return nil, err
	}
	zone := a.Timezone
	if zone == "" {
		zone = out.TimeZone
		s.rememberZone(cal, out.TimeZone)
	}
	o := viewOpts{detailed: detailed, attachments: a.IncludeAttachments, zone: zone, descMax: listDescMax, attendeeMax: attendeeMax}
	events := make([]map[string]any, 0, len(out.Items))
	for i := range out.Items {
		events = append(events, out.Items[i].view(o))
	}
	res := map[string]any{"calendar_id": cal, "time_zone": zone, "events": events, "count": len(events)}
	if rng.min != "" {
		res["time_min"] = rng.min
	}
	if rng.max != "" {
		res["time_max"] = rng.max
	}
	if out.NextPageToken != "" {
		res["next_page_token"] = out.NextPageToken
	}
	return res, nil
}

func (s *Service) getOneEvent(ctx context.Context, cal, id string, a getEventsArgs) (any, error) {
	detailed := a.Detailed == nil || *a.Detailed
	var e event
	q := gapi.Q("fields", eventFields(detailed, a.IncludeAttachments), "timeZone", a.Timezone)
	if err := s.API.Get(ctx, gapi.Calendar, eventPath(cal, id), q, &e); err != nil {
		if st := gapi.StatusOf(err); st == 404 || st == 410 {
			return nil, mcp.UserErr("event %q was not found in calendar %q (it may have been deleted, or it is on another calendar)", id, cal)
		}
		return nil, err
	}
	zone := a.Timezone
	if zone == "" && e.Start != nil {
		zone = e.Start.TimeZone
	}
	o := viewOpts{detailed: detailed, attachments: a.IncludeAttachments, zone: zone, descMax: singleDescMax}
	return map[string]any{"calendar_id": cal, "event": e.view(o)}, nil
}

type timeRange struct{ min, max string }

// listRange resolves time_min/time_max for a listing. time_min defaults to
// now when defaultNow is set. Dates and local times are read in the explicit
// zone or the calendar's own.
func (s *Service) listRange(ctx context.Context, cal, zone, minArg, maxArg string, defaultNow bool) (timeRange, error) {
	tmin, err := optTime("time_min", minArg)
	if err != nil {
		return timeRange{}, err
	}
	tmax, err := optTime("time_max", maxArg)
	if err != nil {
		return timeRange{}, err
	}
	var loc *time.Location
	if (tmin != nil && tmin.needsZone()) || (tmax != nil && tmax.needsZone()) {
		if _, loc, err = s.resolver(ctx, cal, zone).get(); err != nil {
			return timeRange{}, err
		}
	}
	var r timeRange
	var minT time.Time
	switch {
	case tmin != nil:
		minT = tmin.at(loc)
		r.min = tmin.rfc3339(loc)
	case defaultNow:
		minT = s.Now().UTC().Truncate(time.Second)
		r.min = minT.Format(time.RFC3339)
	}
	if tmax != nil {
		maxT := tmax.at(loc)
		r.max = tmax.rfc3339(loc)
		if !minT.IsZero() && !maxT.After(minT) {
			hint := ""
			if tmax.kind == kindDate {
				hint = " (time_max is exclusive: for the whole day " + tmax.date() + " use time_max " + tmax.t.AddDate(0, 0, 1).Format("2006-01-02") + ")"
			}
			return timeRange{}, mcp.UserErr("time_max %s must be after time_min %s%s", r.max, minT.In(maxT.Location()).Format(time.RFC3339), hint)
		}
	}
	return r, nil
}

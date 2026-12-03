package calendar

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

// zoneOf answers calendars.get for the calendar time-zone lookup.
func zoneOf(env *wstest.Env, zone string) {
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}", func(r *gapitest.Req) any {
		if r.Query.Get("fields") != "timeZone" {
			env.T.Errorf("zone lookup %s", r)
		}
		return map[string]any{"timeZone": zone}
	})
}

func newEnv(t *testing.T, opts ...wstest.Option) *wstest.Env {
	env := wstest.New(t, opts...)
	env.Register(New(env.Deps))
	return env
}

func body(t *testing.T, r *gapitest.Req) map[string]any {
	t.Helper()
	m := r.BodyMap()
	if m == nil {
		t.Fatalf("%s: no JSON body", r)
	}
	return m
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestListCalendars(t *testing.T) {
	env := newEnv(t)
	env.Fake.On("GET", gapi.Calendar, "/users/me/calendarList", func(r *gapitest.Req) any {
		if r.Query.Get("maxResults") != "100" || !strings.Contains(r.Query.Get("fields"), "accessRole") || r.Query.Get("showHidden") != "" {
			t.Errorf("request %s", r)
		}
		return map[string]any{"items": []map[string]any{
			{"id": "en.usa#holiday@group.v.calendar.google.com", "summary": "Holidays", "accessRole": "reader", "timeZone": "America/New_York", "selected": true},
			{"id": "me@school.edu", "summary": "me@school.edu", "primary": true, "accessRole": "owner", "timeZone": "America/Chicago",
				"backgroundColor": "#9fe1e7", "selected": true},
			{"id": "c_x@group.calendar.google.com", "summary": "Robotics", "summaryOverride": "Robotics club", "accessRole": "owner", "timeZone": "UTC"},
		}, "nextPageToken": "p2"}
	})
	var out struct {
		Calendars []map[string]any `json:"calendars"`
		Next      string           `json:"next_page_token"`
	}
	env.CallJSON("list_calendars", nil, &out)
	if len(out.Calendars) != 3 || out.Next != "p2" {
		t.Fatalf("got %+v", out)
	}
	p := out.Calendars[0]
	if p["calendar_id"] != "me@school.edu" || p["primary"] != true || p["access_role"] != "owner" || p["time_zone"] != "America/Chicago" || p["color"] != "#9fe1e7" {
		t.Fatalf("primary first: %v", p)
	}
	if c := out.Calendars[1]; c["summary"] != "Robotics club" || c["original_summary"] != "Robotics" || c["shown_in_ui"] != false {
		t.Fatalf("override: %v", c)
	}

	// The zones are now cached: reading dates needs no extra lookup.
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		if r.Query.Get("timeMin") != "2026-10-20T00:00:00-05:00" {
			t.Errorf("timeMin %s", r)
		}
		return map[string]any{"items": []any{}, "timeZone": "America/Chicago"}
	})
	env.Fake.Reset()
	env.CallJSON("get_events", map[string]any{"time_min": "2026-10-20"}, nil)
	if n := len(env.Fake.Requests()); n != 1 {
		t.Fatalf("want one request (zone cached), got %d", n)
	}
}

func TestGetEventsRangeAndOutput(t *testing.T) {
	env := newEnv(t)
	zoneOf(env, "America/New_York")
	const cal = "en.usa#holiday@group.v.calendar.google.com"
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		if r.Param("cal") != cal || !strings.Contains(r.Path, "%23") {
			t.Errorf("path %s", r.Path)
		}
		q := r.Query
		if q.Get("timeMin") != "2026-10-20T00:00:00-04:00" || q.Get("timeMax") != "2026-10-22T00:00:00-04:00" ||
			q.Get("singleEvents") != "true" || q.Get("orderBy") != "startTime" || q.Get("maxResults") != "25" || q.Get("q") != "exam" {
			t.Errorf("query %s", r)
		}
		if f := q.Get("fields"); !strings.HasPrefix(f, "nextPageToken,timeZone,items(") || strings.Contains(f, "description") || strings.Contains(f, "attachments") {
			t.Errorf("fields %s", f)
		}
		return map[string]any{"timeZone": "America/New_York", "nextPageToken": "n2", "items": []map[string]any{
			{"id": "allday", "summary": "Fall break", "start": map[string]any{"date": "2026-10-20"}, "end": map[string]any{"date": "2026-10-22"},
				"status": "confirmed", "htmlLink": "https://www.google.com/calendar/event?eid=x"},
			{"id": "mtg_20261020T130000Z", "summary": "Study group", "recurringEventId": "mtg",
				"start":     map[string]any{"dateTime": "2026-10-20T09:00:00-04:00", "timeZone": "America/New_York"},
				"end":       map[string]any{"dateTime": "2026-10-20T10:00:00-04:00", "timeZone": "America/New_York"},
				"organizer": map[string]any{"email": "teacher@school.edu", "displayName": "Ms. T"},
				"attendees": []map[string]any{
					{"email": "teacher@school.edu", "responseStatus": "accepted", "organizer": true},
					{"email": "me@school.edu", "responseStatus": "tentative", "self": true},
					{"email": "friend@school.edu", "responseStatus": "needsAction", "optional": true},
				},
				"hangoutLink":    "https://meet.google.com/abc-defg-hij",
				"conferenceData": map[string]any{"entryPoints": []map[string]any{{"entryPointType": "phone", "uri": "tel:+1-555"}, {"entryPointType": "video", "uri": "https://meet.google.com/abc-defg-hij"}}},
				"location":       "Room 12", "eventType": "default"},
			{"id": "flight", "summary": "Flight", "start": map[string]any{"dateTime": "2026-10-21T06:45:00-04:00", "timeZone": "Asia/Jerusalem"},
				"end": map[string]any{"dateTime": "2026-10-21T11:50:00-04:00", "timeZone": "Europe/Amsterdam"}, "organizer": map[string]any{"email": "me@school.edu", "self": true}},
			{"id": "gone", "status": "cancelled", "originalStartTime": map[string]any{"date": "2026-10-21"}},
		}}
	})
	var out struct {
		TimeZone string           `json:"time_zone"`
		TimeMin  string           `json:"time_min"`
		TimeMax  string           `json:"time_max"`
		Events   []map[string]any `json:"events"`
		Next     string           `json:"next_page_token"`
		Count    int              `json:"count"`
	}
	env.CallJSON("get_events", map[string]any{"calendar_id": cal, "time_min": "2026-10-20", "time_max": "2026-10-22", "query": "exam"}, &out)
	if out.TimeZone != "America/New_York" || out.TimeMin != "2026-10-20T00:00:00-04:00" || out.Next != "n2" || out.Count != 4 {
		t.Fatalf("got %+v", out)
	}
	allDay := out.Events[0]
	if allDay["all_day"] != true || allDay["start"] != "2026-10-20" || allDay["end"] != "2026-10-22" || allDay["days"] != 2.0 ||
		allDay["last_day"] != "2026-10-21" || allDay["weekday"] != "Tuesday" || allDay["status"] != nil {
		t.Fatalf("all-day: %v", allDay)
	}
	mtg := out.Events[1]
	if mtg["start"] != "2026-10-20T09:00:00-04:00" || mtg["weekday"] != "Tuesday" || mtg["my_response"] != "tentative" || mtg["organizer"] != "Ms. T <teacher@school.edu>" ||
		mtg["meet_link"] != "https://meet.google.com/abc-defg-hij" || mtg["recurring_event_id"] != "mtg" || mtg["time_zone"] != nil || mtg["event_type"] != nil {
		t.Fatalf("meeting: %v", mtg)
	}
	if atts := mtg["attendees"].([]any); len(atts) != 3 || jsonOf(atts[2]) != `{"email":"friend@school.edu","optional":true,"response":"needsAction"}` {
		t.Fatalf("attendees: %v", atts)
	}
	flight := out.Events[2]
	if flight["time_zone"] != "Asia/Jerusalem" || flight["end_time_zone"] != "Europe/Amsterdam" || flight["organizer_is_me"] != true || flight["my_response"] != nil {
		t.Fatalf("flight: %v", flight)
	}
	if gone := out.Events[3]; gone["status"] != "cancelled" || gone["start"] != "2026-10-21" {
		t.Fatalf("tombstone: %v", gone)
	}
}

func TestGetEventsDefaultsAndValidation(t *testing.T) {
	env := newEnv(t)
	var last *gapitest.Req
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		last = r
		return map[string]any{"items": []any{}, "timeZone": "UTC"}
	})
	// Default: from now, expanded and sorted.
	env.CallJSON("get_events", nil, nil)
	if last.Param("cal") != "primary" || last.Query.Get("timeMin") != "2026-10-14T15:04:05Z" || last.Query.Get("orderBy") != "startTime" || last.Query.Get("timeMax") != "" {
		t.Fatalf("defaults %s", last)
	}
	// Unexpanded series: no default time_min and no ordering; detailed fields.
	env.CallJSON("get_events", map[string]any{"single_events": false, "detailed": true, "max_results": 500}, nil)
	if last.Query.Get("timeMin") != "" || last.Query.Get("orderBy") != "" || last.Query.Get("singleEvents") != "false" || last.Query.Get("maxResults") != "250" ||
		!strings.Contains(last.Query.Get("fields"), "description") {
		t.Fatalf("unexpanded %s", last)
	}
	// An explicit zone reads local times without a calendar lookup and is sent as timeZone.
	env.CallJSON("get_events", map[string]any{"timezone": "Europe/London", "time_min": "2026-07-01T09:00", "time_max": "2026-07-01T17:30:00"}, nil)
	if last.Query.Get("timeMin") != "2026-07-01T09:00:00+01:00" || last.Query.Get("timeMax") != "2026-07-01T17:30:00+01:00" || last.Query.Get("timeZone") != "Europe/London" {
		t.Fatalf("zone %s", last)
	}

	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"page_token": "p"}, "page_token needs time_min"},
		{map[string]any{"time_min": "2026-10-20", "time_max": "2026-10-20", "timezone": "UTC"}, "time_max is exclusive: for the whole day 2026-10-20 use time_max 2026-10-21"},
		{map[string]any{"time_min": "next friday"}, "is not a date"},
		{map[string]any{"timezone": "Eastern"}, "unknown time zone"},
		{map[string]any{"calendar_id": "My Calendar"}, "not a calendar ID"},
	} {
		if msg := env.CallErr("get_events", c.args); !strings.Contains(msg, c.want) {
			t.Fatalf("%v: %s", c.args, msg)
		}
	}
}

func TestGetOneEventDetailed(t *testing.T) {
	env := newEnv(t)
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		if r.Param("id") == "missing" {
			return gapitest.Error(404, "notFound", "Not Found")
		}
		if !strings.Contains(r.Query.Get("fields"), "description") || strings.HasPrefix(r.Query.Get("fields"), "nextPageToken") {
			t.Errorf("fields %s", r)
		}
		return map[string]any{"id": r.Param("id"), "summary": "Review", "description": `Agenda<br><a href="https://docs.google.com/d/1">doc</a>`,
			"start": map[string]any{"dateTime": "2026-10-20T15:00:00Z", "timeZone": "UTC"}, "end": map[string]any{"dateTime": "2026-10-20T16:00:00Z", "timeZone": "UTC"},
			"reminders":      map[string]any{"useDefault": false, "overrides": []map[string]any{{"method": "popup", "minutes": 10}}},
			"attachments":    []map[string]any{{"fileId": "f1", "fileUrl": "https://drive.google.com/open?id=f1", "title": "Slides", "mimeType": "application/pdf"}},
			"conferenceData": map[string]any{"conferenceId": "abc", "conferenceSolution": map[string]any{"name": "Google Meet"}, "entryPoints": []map[string]any{{"entryPointType": "video", "uri": "https://meet.google.com/abc", "label": "meet.google.com/abc"}}},
			"attendees":      []map[string]any{{"email": "a@x.com", "responseStatus": "declined", "comment": "  sick\n today "}},
			"visibility":     "private", "transparency": "transparent", "guestsCanInviteOthers": false,
			"recurringEventId": "series", "originalStartTime": map[string]any{"dateTime": "2026-10-20T15:00:00Z"},
			"outOfOfficeProperties": nil, "creator": map[string]any{"email": "boss@x.com"}, "organizer": map[string]any{"email": "a@x.com"}}
	})
	var out struct {
		Event map[string]any `json:"event"`
	}
	env.CallJSON("get_events", map[string]any{"event_id": "ev1", "time_min": "ignored?"}, &out)
	e := out.Event
	if e["description"] != "Agenda\ndoc (https://docs.google.com/d/1)" || e["visibility"] != "private" || e["guests_can_invite_others"] != false ||
		e["creator"] != "boss@x.com" || e["original_start_time"] != "2026-10-20T15:00:00Z" || e["transparency"] == nil {
		t.Fatalf("detailed: %v", e)
	}
	if jsonOf(e["reminders"]) != `{"overrides":[{"method":"popup","minutes":10}],"use_default":false}` {
		t.Fatalf("reminders %v", e["reminders"])
	}
	if jsonOf(e["attachments"]) != `[{"file_id":"f1","mime_type":"application/pdf","title":"Slides","url":"https://drive.google.com/open?id=f1"}]` {
		t.Fatalf("attachments %v", e["attachments"])
	}
	if c := e["conference"].(map[string]any); c["solution"] != "Google Meet" || c["conference_id"] != "abc" {
		t.Fatalf("conference %v", c)
	}
	if a := e["attendees"].([]any)[0].(map[string]any); a["comment"] != "sick today" {
		t.Fatalf("attendee comment %v", a)
	}
	if msg := env.CallErr("get_events", map[string]any{"event_id": "missing"}); !strings.Contains(msg, `event "missing" was not found`) {
		t.Fatal(msg)
	}
}

func TestGoogleErrorIsShown(t *testing.T) {
	env := newEnv(t)
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		return gapitest.Error(403, "insufficientPermissions", "Request had insufficient authentication scopes.")
	})
	if msg := env.CallErr("get_events", nil); !strings.Contains(msg, "Google Calendar returned HTTP 403") || !strings.Contains(msg, "appsscript.json") {
		t.Fatal(msg)
	}
	// A failing zone lookup explains how to avoid it.
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}", func(r *gapitest.Req) any { return gapitest.Error(404, "notFound", "Not Found") })
	if msg := env.CallErr("get_events", map[string]any{"calendar_id": "x@y.z", "time_min": "2026-10-20"}); !strings.Contains(msg, "pass timezone") {
		t.Fatal(msg)
	}
}

func TestReadOnlyAndTiers(t *testing.T) {
	env := newEnv(t, wstest.ReadOnly)
	if got := strings.Join(env.ToolNames(), ","); got != "list_calendars,get_events,query_freebusy" {
		t.Fatalf("read-only tools: %s", got)
	}
	env = newEnv(t, wstest.Tier("core"))
	if got := strings.Join(env.ToolNames(), ","); got != "list_calendars,get_events,manage_event" {
		t.Fatalf("core tools: %s", got)
	}
	env = newEnv(t, wstest.Tier("extended"))
	if n := len(env.ToolNames()); n != 7 {
		t.Fatalf("extended tools: %v", env.ToolNames())
	}
	for _, tool := range env.Reg.Tools() {
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || schema["additionalProperties"] != false {
			t.Fatalf("%s schema: %v", tool.Name, err)
		}
		if tool.Name != "list_calendars" && tool.Name != "get_events" && tool.Name != "query_freebusy" && !strings.Contains(tool.Description, "only use") {
			t.Fatalf("%s: write tool description must say to use it only when asked", tool.Name)
		}
	}
}

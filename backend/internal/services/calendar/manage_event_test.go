package calendar

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
)

// echoEvent answers an insert/patch with the body plus server fields.
func echoEvent(r *gapitest.Req, id string) map[string]any {
	m := r.BodyMap()
	if m == nil {
		m = map[string]any{}
	}
	m["id"], m["htmlLink"] = id, "https://www.google.com/calendar/event?eid="+id
	if cd, ok := m["conferenceData"].(map[string]any); ok && cd["createRequest"] != nil {
		m["hangoutLink"] = "https://meet.google.com/new-meet-link"
	}
	return m
}

func TestCreateEventAllDayAndLocal(t *testing.T) {
	env := newEnv(t)
	zoneOf(env, "America/New_York")
	var got []*gapitest.Req
	env.Fake.On("POST", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		got = append(got, r)
		return echoEvent(r, "new1")
	})

	// Same start and end date: a one-day all-day event (end is exclusive).
	var out struct {
		Created bool           `json:"created"`
		Event   map[string]any `json:"event"`
		Note    string         `json:"note"`
	}
	env.CallJSON("manage_event", map[string]any{"action": "create", "summary": "Field trip", "start_time": "2026-10-20", "end_time": "2026-10-20"}, &out)
	b := body(t, got[0])
	if jsonOf(b["start"]) != `{"date":"2026-10-20"}` || jsonOf(b["end"]) != `{"date":"2026-10-21"}` || b["summary"] != "Field trip" {
		t.Fatalf("all-day body %v", b)
	}
	if got[0].Query.Get("sendUpdates") != "all" || got[0].Query.Get("conferenceDataVersion") != "" || got[0].Query.Get("supportsAttachments") != "" {
		t.Fatalf("all-day query %s", got[0])
	}
	if !out.Created || !strings.Contains(out.Note, "exclusive") || out.Event["all_day"] != true || out.Event["days"] != 1.0 {
		t.Fatalf("all-day out %+v", out)
	}
	// No zone lookup was needed for dates.
	if n := len(env.Fake.Find("GET", gapi.Calendar, "/calendars/")); n != 0 {
		t.Fatalf("unexpected zone lookups: %d", n)
	}

	// Local wall-clock times use the calendar's zone; Google resolves DST.
	env.CallJSON("manage_event", map[string]any{"action": "create", "summary": "Club", "calendar_id": "c_1@group.calendar.google.com",
		"start_time": "2026-11-02T15:30", "end_time": "2026-11-02T17:00", "send_updates": "none",
		"recurrence": "RRULE:FREQ=WEEKLY;BYDAY=MO,WE;COUNT=8", "description": "", "location": "Gym"}, &out)
	b = body(t, got[1])
	if jsonOf(b["start"]) != `{"dateTime":"2026-11-02T15:30:00","timeZone":"America/New_York"}` ||
		jsonOf(b["end"]) != `{"dateTime":"2026-11-02T17:00:00","timeZone":"America/New_York"}` ||
		jsonOf(b["recurrence"]) != `["RRULE:FREQ=WEEKLY;BYDAY=MO,WE;COUNT=8"]` || b["location"] != "Gym" {
		t.Fatalf("local body %v", b)
	}
	if _, ok := b["description"]; ok {
		t.Fatal("empty description sent on create")
	}
	if got[1].Param("cal") != "c_1@group.calendar.google.com" || got[1].Query.Get("sendUpdates") != "none" {
		t.Fatalf("local request %s", got[1])
	}

	// Offset times with a zone are converted into it; per-boundary zones win.
	env.CallJSON("manage_event", map[string]any{"action": "create", "summary": "Flight", "start_time": "2026-08-21T13:45", "end_time": "2026-08-21T17:50",
		"start_timezone": "Asia/Jerusalem", "end_timezone": "Europe/Amsterdam"}, &out)
	b = body(t, got[2])
	if jsonOf(b["start"]) != `{"dateTime":"2026-08-21T13:45:00","timeZone":"Asia/Jerusalem"}` || jsonOf(b["end"]) != `{"dateTime":"2026-08-21T17:50:00","timeZone":"Europe/Amsterdam"}` {
		t.Fatalf("flight body %v", b)
	}
	env.CallJSON("manage_event", map[string]any{"action": "create", "summary": "Call", "start_time": "2026-10-20T13:00:00Z", "end_time": "2026-10-20T14:00:00Z",
		"timezone": "America/Los_Angeles"}, &out)
	b = body(t, got[3])
	if jsonOf(b["start"]) != `{"dateTime":"2026-10-20T06:00:00-07:00","timeZone":"America/Los_Angeles"}` {
		t.Fatalf("converted body %v", b)
	}
	if out.Event["duration_minutes"] != 60.0 {
		t.Fatalf("duration %v", out.Event)
	}
	// Plain instants without zone or recurrence are sent unchanged.
	env.CallJSON("manage_event", map[string]any{"action": "create", "summary": "Quick", "start_time": "2026-10-20T13:00:00-04:00", "end_time": "2026-10-20T13:30:00-04:00"}, &out)
	if b = body(t, got[4]); jsonOf(b["start"]) != `{"dateTime":"2026-10-20T13:00:00-04:00"}` {
		t.Fatalf("instant body %v", b)
	}
}

func TestCreateEventExtras(t *testing.T) {
	env := newEnv(t)
	env.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		switch r.Param("id") {
		case "doc1":
			if r.Query.Get("supportsAllDrives") != "true" {
				t.Errorf("drive lookup %s", r)
			}
			return map[string]any{"id": "doc1", "name": "Lab report", "mimeType": "application/vnd.google-apps.document", "webViewLink": "https://docs.google.com/document/d/doc1/edit"}
		case "noscope":
			return gapitest.Error(403, "insufficientPermissions", "no drive scope")
		}
		return gapitest.Error(404, "notFound", "File not found")
	})
	var req *gapitest.Req
	env.Fake.On("POST", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		req = r
		return echoEvent(r, "new2")
	})
	var out struct {
		Event map[string]any `json:"event"`
	}
	env.CallJSON("manage_event", map[string]any{"action": "create", "summary": "Project", "start_time": "2026-10-20T13:00:00Z", "end_time": "2026-10-20T14:00:00Z",
		"attendees":       []any{"a@school.edu", map[string]any{"email": "b@school.edu", "optional": true}, map[string]any{"email": "c@school.edu", "response_status": "accepted"}},
		"add_google_meet": true, "reminders": `[{"method":"POPUP","minutes":15},{"method":"email","minutes":1440}]`,
		"color_id": "Tomato", "visibility": "private", "transparency": "transparent", "guests_can_modify": true, "guests_can_see_other_guests": false,
		"attachments": []string{"https://docs.google.com/document/d/doc1/edit", "noscope"}}, &out)
	b := body(t, req)
	if jsonOf(b["attendees"]) != `[{"email":"a@school.edu"},{"email":"b@school.edu","optional":true},{"email":"c@school.edu","responseStatus":"accepted"}]` {
		t.Fatalf("attendees %v", b["attendees"])
	}
	cr := b["conferenceData"].(map[string]any)["createRequest"].(map[string]any)
	if len(cr["requestId"].(string)) != 32 || jsonOf(cr["conferenceSolutionKey"]) != `{"type":"hangoutsMeet"}` {
		t.Fatalf("meet %v", cr)
	}
	if jsonOf(b["reminders"]) != `{"overrides":[{"method":"popup","minutes":15},{"method":"email","minutes":1440}],"useDefault":false}` {
		t.Fatalf("reminders %v", b["reminders"])
	}
	if b["colorId"] != "11" || b["visibility"] != "private" || b["transparency"] != "transparent" || b["guestsCanModify"] != true || b["guestsCanSeeOtherGuests"] != false {
		t.Fatalf("flags %v", b)
	}
	if _, ok := b["guestsCanInviteOthers"]; ok {
		t.Fatal("unset flag sent")
	}
	if jsonOf(b["attachments"]) != `[{"fileUrl":"https://docs.google.com/document/d/doc1/edit","mimeType":"application/vnd.google-apps.document","title":"Lab report"},`+
		`{"fileUrl":"https://drive.google.com/open?id=noscope","mimeType":"application/vnd.google-apps.drive-sdk","title":"Drive attachment"}]` {
		t.Fatalf("attachments %v", b["attachments"])
	}
	if req.Query.Get("conferenceDataVersion") != "1" || req.Query.Get("supportsAttachments") != "true" {
		t.Fatalf("query %s", req)
	}
	// Both Drive lookups went in one round trip.
	if calls := env.Fake.Calls(); len(calls) != 2 {
		t.Fatalf("round trips: %v", calls)
	}
	if out.Event["meet_link"] != "https://meet.google.com/new-meet-link" || len(out.Event["attachments"].([]any)) != 2 {
		t.Fatalf("output %v", out.Event)
	}

	// Third-party conference helper.
	env.CallJSON("manage_event", map[string]any{"action": "create", "summary": "Zoom", "start_time": "2026-10-20T13:00:00Z", "end_time": "2026-10-20T14:00:00Z",
		"conference_provider": "zoom", "conference_uri": "https://zoom.us/j/1", "conference_passcode": "42"}, nil)
	if cd := jsonOf(body(t, req)["conferenceData"]); cd != `{"conferenceSolution":{"key":{"type":"addOn"},"name":"Zoom Meeting"},"entryPoints":[{"entryPointType":"video","label":"Zoom Meeting","passcode":"42","uri":"https://zoom.us/j/1"}]}` {
		t.Fatalf("zoom %s", cd)
	}

	base := map[string]any{"action": "create", "summary": "x", "start_time": "2026-10-20T13:00:00Z", "end_time": "2026-10-20T14:00:00Z"}
	with := func(kv ...any) map[string]any {
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{with("summary", ""), "summary is required"},
		{with("end_time", nil), "end_time is required"},
		{with("end_time", "2026-10-21"), "both be dates"},
		{with("end_time", "2026-10-20T12:00:00Z"), "before start_time"},
		{with("timezone", "PST"), "unknown time zone"},
		{with("color_id", "purple"), "color_id"},
		{with("reminders", []any{map[string]any{"method": "sms", "minutes": 5}}), "popup or email"},
		{with("reminders", []any{map[string]any{"method": "popup", "minutes": 1.5}}), "whole number"},
		{with("reminders", `[{"method":"popup","minutes":1},{"method":"popup","minutes":2},{"method":"popup","minutes":3},{"method":"popup","minutes":4},{"method":"popup","minutes":5},{"method":"popup","minutes":6}]`), "at most 5"},
		{with("reminders", []any{map[string]any{"method": "popup", "minutes": 5}}, "use_default_reminders", true), "replace the calendar's defaults"},
		{with("attendees", []any{"not-an-email"}), "not an email"},
		{with("attendees", []any{map[string]any{"email": "a@b.c", "role": "x"}}), "unknown attendee field"},
		{with("send_updates", "everyone"), "send_updates must be one of"},
		{with("visibility", "secret"), "visibility must be one of"},
		{with("add_google_meet", true, "conference_provider", "zoom", "conference_uri", "https://zoom.us/j/1"), "not both"},
		{with("conference_provider", "zoom"), "both needed"},
		{with("recurrence", []string{"WEEKLY"}), "must start with RRULE"},
		{with("attachments", []string{"missing"}), `Drive file "missing" was not found`},
		{with("action", "cancel"), "action must be one of"},
		{with("this_and_following", true), "only applies to action update"},
	} {
		if msg := env.CallErr("manage_event", c.args); !strings.Contains(msg, c.want) {
			t.Fatalf("%v: %s", c.args, msg)
		}
	}
}

func TestUpdateEventPatchesOnlyGivenFields(t *testing.T) {
	env := newEnv(t)
	var req *gapitest.Req
	env.Fake.On("PATCH", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		req = r
		if r.Param("id") == "gone" {
			return gapitest.Error(410, "deleted", "Resource has been deleted")
		}
		return echoEvent(r, r.Param("id"))
	})
	var out map[string]any
	env.CallJSON("manage_event", map[string]any{"action": "update", "event_id": "e1", "summary": "Renamed"}, &out)
	if req.Method != "PATCH" || string(req.Body) != `{"summary":"Renamed"}` || req.Query.Get("conferenceDataVersion") != "1" || req.Query.Get("sendUpdates") != "all" {
		t.Fatalf("patch %s %s", req, req.Body)
	}
	if out["updated"] != true {
		t.Fatalf("out %v", out)
	}

	env.CallJSON("manage_event", map[string]any{"action": "update", "event_id": "e1", "add_google_meet": false, "use_default_reminders": true,
		"description": "", "attendees": []any{}, "attachments": []any{}, "start_time": "2026-10-20", "end_time": "2026-10-21"}, &out)
	b := body(t, req)
	if v, ok := b["conferenceData"]; !ok || v != nil {
		t.Fatalf("meet removal %v", b)
	}
	if jsonOf(b["reminders"]) != `{"overrides":null,"useDefault":true}` || b["description"] != "" ||
		jsonOf(b["attendees"]) != `[]` || jsonOf(b["attachments"]) != `[]` || req.Query.Get("supportsAttachments") != "true" {
		t.Fatalf("clearing %v", b)
	}
	if jsonOf(b["start"]) != `{"date":"2026-10-20","dateTime":null,"timeZone":null}` {
		t.Fatalf("all-day patch %v", b["start"])
	}
	if out["google_meet_removed"] != true {
		t.Fatalf("out %v", out)
	}

	if msg := env.CallErr("manage_event", map[string]any{"action": "update", "event_id": "e1"}); !strings.Contains(msg, "at least one field") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_event", map[string]any{"action": "update", "event_id": "e1", "timezone": "UTC"}); !strings.Contains(msg, "timezone only applies") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_event", map[string]any{"action": "update", "summary": "x"}); !strings.Contains(msg, "event_id is required") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_event", map[string]any{"action": "update", "event_id": "gone", "summary": "x"}); !strings.Contains(msg, "was not found") {
		t.Fatal(msg)
	}
}

func TestDeleteMoveEvent(t *testing.T) {
	env := newEnv(t)
	env.Fake.On("DELETE", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		if r.Query.Get("sendUpdates") != "none" {
			t.Errorf("delete %s", r)
		}
		if r.Param("id") == "gone" {
			return gapitest.Error(410, "deleted", "Resource has been deleted")
		}
		return nil
	})
	env.Fake.On("POST", gapi.Calendar, "/calendars/{cal}/events/{id}/move", func(r *gapitest.Req) any {
		if r.Param("cal") != "primary" || r.Query.Get("destination") != "c_2@group.calendar.google.com" || r.Query.Get("sendUpdates") != "none" {
			t.Errorf("move %s", r)
		}
		return map[string]any{"id": r.Param("id"), "summary": "Moved", "organizer": map[string]any{"email": "c_2@group.calendar.google.com"}}
	})
	var out map[string]any
	env.CallJSON("manage_event", map[string]any{"action": "delete", "event_id": "e1", "send_updates": "none"}, &out)
	if out["deleted"] != true || out["event_id"] != "e1" {
		t.Fatalf("delete %v", out)
	}
	if msg := env.CallErr("manage_event", map[string]any{"action": "delete", "event_id": "gone", "send_updates": "none"}); !strings.Contains(msg, "already be deleted") {
		t.Fatal(msg)
	}
	env.CallJSON("manage_event", map[string]any{"action": "move", "event_id": "e1", "destination_calendar_id": "c_2@group.calendar.google.com"}, &out)
	if out["moved"] != true || out["to_calendar_id"] != "c_2@group.calendar.google.com" {
		t.Fatalf("move %v", out)
	}
	if msg := env.CallErr("manage_event", map[string]any{"action": "move", "event_id": "e1"}); !strings.Contains(msg, "destination_calendar_id is required") {
		t.Fatal(msg)
	}
}

func TestRSVP(t *testing.T) {
	env := newEnv(t)
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		if r.Query.Get("maxAttendees") != "1" {
			t.Errorf("rsvp read %s", r)
		}
		switch r.Param("id") {
		case "mine":
			return map[string]any{"summary": "My party", "organizer": map[string]any{"email": "me@x.com", "self": true}, "attendees": []any{}}
		case "uninvited":
			return map[string]any{"summary": "Other", "organizer": map[string]any{"email": "o@x.com"}, "attendees": []map[string]any{{"email": "o@x.com"}}}
		}
		// maxAttendees=1 on an event with more guests: only the user's entry.
		return map[string]any{"summary": "Seminar", "organizer": map[string]any{"email": "o@x.com"}, "attendeesOmitted": true, "attendees": []map[string]any{
			{"email": "me@x.com", "responseStatus": "needsAction", "self": true, "additionalGuests": 1},
		}}
	})
	env.Fake.On("PATCH", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		// Only the user's own entry, flagged as a partial list: other guests
		// (including any added since the read) are left alone.
		if string(r.Body) != `{"attendees":[{"additionalGuests":1,"comment":"Running late","email":"me@x.com","responseStatus":"accepted"}],"attendeesOmitted":true}` {
			t.Errorf("rsvp body %s", r.Body)
		}
		if r.Query.Get("sendUpdates") != "all" || r.Query.Get("maxAttendees") != "1" {
			t.Errorf("rsvp query %s", r)
		}
		return map[string]any{"id": r.Param("id"), "summary": "Seminar", "attendees": []map[string]any{{"email": "me@x.com", "responseStatus": "accepted", "self": true, "comment": "Running late"}}}
	})
	var out map[string]any
	env.CallJSON("manage_event", map[string]any{"action": "rsvp", "event_id": "ev", "response": "accepted", "rsvp_comment": "Running late"}, &out)
	if out["response"] != "accepted" || out["comment"] != "Running late" || out["summary"] != "Seminar" {
		t.Fatalf("rsvp %v", out)
	}
	if msg := env.CallErr("manage_event", map[string]any{"action": "rsvp", "event_id": "mine", "response": "accepted"}); !strings.Contains(msg, "you organize") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_event", map[string]any{"action": "rsvp", "event_id": "uninvited", "response": "declined"}); !strings.Contains(msg, "not on the guest list") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_event", map[string]any{"action": "rsvp", "event_id": "ev", "response": "maybe"}); !strings.Contains(msg, "response must be one of") {
		t.Fatal(msg)
	}
}

func TestUpdateThisAndFollowing(t *testing.T) {
	env := newEnv(t)
	zoneOf(env, "America/New_York")
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		switch r.Param("id") {
		case "ser_20261021T130000Z":
			return map[string]any{"id": "ser_20261021T130000Z", "status": "confirmed", "recurringEventId": "ser",
				"originalStartTime": map[string]any{"dateTime": "2026-10-21T09:00:00-04:00", "timeZone": "America/New_York"}}
		case "ser":
			return map[string]any{"id": "ser", "etag": "x", "iCalUID": "ser@google.com", "summary": "Lab", "location": "Room 1",
				"start":          map[string]any{"dateTime": "2026-10-07T09:00:00-04:00", "timeZone": "America/New_York"},
				"end":            map[string]any{"dateTime": "2026-10-07T10:30:00-04:00", "timeZone": "America/New_York"},
				"recurrence":     []string{"RRULE:FREQ=WEEKLY;BYDAY=WE"},
				"organizer":      map[string]any{"email": "me@x.com", "self": true},
				"attendees":      []map[string]any{{"email": "a@x.com"}},
				"conferenceData": map[string]any{"conferenceId": "abc", "createRequest": map[string]any{"requestId": "old"}}}
		}
		return gapitest.Error(404, "notFound", "Not Found")
	})
	var patched, inserted *gapitest.Req
	env.Fake.On("PATCH", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		patched = r
		return map[string]any{"id": r.Param("id")}
	})
	env.Fake.On("POST", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		inserted = r
		return echoEvent(r, r.BodyMap()["id"].(string))
	})
	var out map[string]any
	env.CallJSON("manage_event", map[string]any{"action": "update", "event_id": "ser_20261021T130000Z", "this_and_following": true, "location": "Room 2"}, &out)
	if patched.Param("id") != "ser" || string(patched.Body) != `{"recurrence":["RRULE:FREQ=WEEKLY;BYDAY=WE;UNTIL=20261021T125959Z"]}` {
		t.Fatalf("truncate %s %s", patched, patched.Body)
	}
	b := body(t, inserted)
	if b["location"] != "Room 2" || b["summary"] != "Lab" || b["etag"] != nil || b["iCalUID"] != nil || b["organizer"] != nil || len(b["id"].(string)) != 32 {
		t.Fatalf("new series %v", b)
	}
	if jsonOf(b["start"]) != `{"dateTime":"2026-10-21T09:00:00-04:00","timeZone":"America/New_York"}` ||
		jsonOf(b["end"]) != `{"dateTime":"2026-10-21T10:30:00-04:00","timeZone":"America/New_York"}` ||
		jsonOf(b["recurrence"]) != `["RRULE:FREQ=WEEKLY;BYDAY=WE"]` || jsonOf(b["conferenceData"]) != `{"conferenceId":"abc"}` {
		t.Fatalf("new series times %v", b)
	}
	if inserted.Query.Get("conferenceDataVersion") != "1" {
		t.Fatalf("insert %s", inserted)
	}
	if out["this_and_following"] != true || out["previous_series_id"] != "ser" {
		t.Fatalf("out %v", out)
	}
	if msg := env.CallErr("manage_event", map[string]any{"action": "update", "event_id": "ser", "this_and_following": true, "summary": "x"}); !strings.Contains(msg, "not an occurrence") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_event", map[string]any{"action": "update", "event_id": "ser_20261021T130000Z", "this_and_following": true,
		"start_time": "2026-10-21T10:00"}); !strings.Contains(msg, "both start_time and end_time") {
		t.Fatal(msg)
	}
}

func TestSplitAllDaySeries(t *testing.T) {
	env := newEnv(t)
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		if r.Param("id") == "day_20261021" {
			return map[string]any{"id": "day_20261021", "status": "confirmed", "recurringEventId": "day", "originalStartTime": map[string]any{"date": "2026-10-21"}}
		}
		return map[string]any{"id": "day", "summary": "Duty", "start": map[string]any{"date": "2026-10-07"}, "end": map[string]any{"date": "2026-10-08"},
			"recurrence": []string{"RRULE:FREQ=WEEKLY;COUNT=10"}}
	})
	var patched, inserted *gapitest.Req
	env.Fake.On("PATCH", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any { patched = r; return map[string]any{"id": "day"} })
	env.Fake.On("POST", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any { inserted = r; return echoEvent(r, "new") })

	if msg := env.CallErr("manage_event", map[string]any{"action": "update", "event_id": "day_20261021", "this_and_following": true, "summary": "x"}); !strings.Contains(msg, "COUNT") {
		t.Fatal(msg)
	}
	if patched != nil || inserted != nil {
		t.Fatal("series changed after a refused split")
	}
	env.CallJSON("manage_event", map[string]any{"action": "update", "event_id": "day_20261021", "this_and_following": true,
		"recurrence": []string{"RRULE:FREQ=WEEKLY;COUNT=3"}}, nil)
	if string(patched.Body) != `{"recurrence":["RRULE:FREQ=WEEKLY;UNTIL=20261020"]}` {
		t.Fatalf("truncate %s", patched.Body)
	}
	b := body(t, inserted)
	if jsonOf(b["start"]) != `{"date":"2026-10-21"}` || jsonOf(b["end"]) != `{"date":"2026-10-22"}` || jsonOf(b["recurrence"]) != `["RRULE:FREQ=WEEKLY;COUNT=3"]` {
		t.Fatalf("new series %v", b)
	}
}

// An event link names its calendar: it is used when calendar_id is not
// given, and a calendar_id for another calendar is refused.
func TestEventLinkCalendar(t *testing.T) {
	env := newEnv(t)
	link := func(eid string) string {
		return "https://www.google.com/calendar/event?eid=" + base64.RawURLEncoding.EncodeToString([]byte(eid))
	}
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}", func(r *gapitest.Req) any {
		if r.Param("cal") != "primary" || r.Query.Get("fields") != "id" {
			t.Errorf("primary lookup %s", r)
		}
		return map[string]any{"id": "me@school.edu"}
	})
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		return map[string]any{"id": r.Param("id"), "summary": "Club", "start": map[string]any{"dateTime": "2026-10-20T15:00:00Z"}}
	})
	var deleted []string
	env.Fake.On("DELETE", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		deleted = append(deleted, r.Param("cal")+" "+r.Param("id"))
		return nil
	})

	var out map[string]any
	env.CallJSON("get_events", map[string]any{"event_id": link("ev1 c_club@g")}, &out)
	if out["calendar_id"] != "c_club@group.calendar.google.com" {
		t.Fatalf("get_events %v", out)
	}
	if r := env.Fake.Last(); r.Param("cal") != "c_club@group.calendar.google.com" || r.Param("id") != "ev1" {
		t.Fatalf("read %s", r)
	}
	env.CallJSON("manage_event", map[string]any{"action": "delete", "event_id": link("ev1 c_club@g")}, &out)
	// The same calendar spelled out, or "primary" when that is the link's.
	env.CallJSON("manage_event", map[string]any{"action": "delete", "event_id": link("ev2 c_club@g"), "calendar_id": "c_club@group.calendar.google.com"}, nil)
	env.CallJSON("manage_event", map[string]any{"action": "delete", "event_id": link("ev3 me@school.edu"), "calendar_id": "primary"}, &out)
	if jsonOf(deleted) != `["c_club@group.calendar.google.com ev1","c_club@group.calendar.google.com ev2","me@school.edu ev3"]` || out["calendar_id"] != "me@school.edu" {
		t.Fatalf("deleted %v, out %v", deleted, out)
	}
	for _, cal := range []string{"other@x.com", "primary"} {
		msg := env.CallErr("manage_event", map[string]any{"action": "delete", "event_id": link("ev4 c_club@g"), "calendar_id": cal})
		if !strings.Contains(msg, `the event link is for event "ev4" on calendar "c_club@group.calendar.google.com"`) {
			t.Fatal(msg)
		}
	}
	if msg := env.CallErr("get_events", map[string]any{"event_id": link("ev4 c_club@g"), "calendar_id": "other@x.com"}); !strings.Contains(msg, "leave calendar_id out") {
		t.Fatal(msg)
	}
	if len(deleted) != 3 {
		t.Fatalf("conflicting calendar_id deleted %v", deleted)
	}
}

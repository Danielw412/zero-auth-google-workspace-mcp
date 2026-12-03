package calendar

import (
	"context"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

func TestManageCalendar(t *testing.T) {
	env := newEnv(t)
	env.Fake.On("POST", gapi.Calendar, "/calendars", func(r *gapitest.Req) any {
		if string(r.Body) != `{"description":"Homework","summary":"School","timeZone":"America/Chicago"}` {
			t.Errorf("create %s", r.Body)
		}
		return map[string]any{"id": "c_new@group.calendar.google.com", "summary": "School", "description": "Homework", "timeZone": "America/Chicago"}
	})
	env.Fake.On("PATCH", gapi.Calendar, "/calendars/{cal}", func(r *gapitest.Req) any {
		if string(r.Body) != `{"summary":"School 2"}` || r.Param("cal") != "c_new@group.calendar.google.com" {
			t.Errorf("update %s %s", r, r.Body)
		}
		return map[string]any{"id": r.Param("cal"), "summary": "School 2", "timeZone": "America/Chicago"}
	})
	env.Fake.On("DELETE", gapi.Calendar, "/calendars/{cal}", func(r *gapitest.Req) any {
		if r.Param("cal") == "shared@x.com" {
			return gapitest.Error(403, "forbidden", "Forbidden")
		}
		return nil
	})
	env.Fake.On("POST", gapi.Calendar, "/users/me/calendarList", func(r *gapitest.Req) any {
		if string(r.Body) != `{"id":"en.usa#holiday@group.v.calendar.google.com"}` {
			t.Errorf("subscribe %s", r.Body)
		}
		return map[string]any{"id": "en.usa#holiday@group.v.calendar.google.com", "summary": "Holidays", "accessRole": "reader", "selected": true}
	})
	env.Fake.On("DELETE", gapi.Calendar, "/users/me/calendarList/{cal}", func(r *gapitest.Req) any {
		if r.Param("cal") != "en.usa#holiday@group.v.calendar.google.com" {
			t.Errorf("unsubscribe %s", r)
		}
		return nil
	})
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/acl", func(r *gapitest.Req) any {
		return map[string]any{"items": []map[string]any{
			{"id": "user:me@x.com", "role": "owner", "scope": map[string]any{"type": "user", "value": "me@x.com"}},
			{"id": "default", "role": "freeBusyReader", "scope": map[string]any{"type": "default"}},
		}}
	})
	env.Fake.On("POST", gapi.Calendar, "/calendars/{cal}/acl", func(r *gapitest.Req) any {
		if string(r.Body) != `{"role":"reader","scope":{"type":"user","value":"friend@x.com"}}` || r.Query.Get("sendNotifications") != "false" {
			t.Errorf("share %s %s", r, r.Body)
		}
		return map[string]any{"id": "user:friend@x.com", "role": "reader", "scope": map[string]any{"type": "user", "value": "friend@x.com"}}
	})
	env.Fake.On("PATCH", gapi.Calendar, "/calendars/{cal}/acl/{rule}", func(r *gapitest.Req) any {
		if r.Param("rule") != "user:friend@x.com" || string(r.Body) != `{"role":"writer"}` || r.Query.Get("sendNotifications") != "true" {
			t.Errorf("update_sharing %s %s", r, r.Body)
		}
		return map[string]any{"id": r.Param("rule"), "role": "writer", "scope": map[string]any{"type": "user", "value": "friend@x.com"}}
	})
	env.Fake.On("DELETE", gapi.Calendar, "/calendars/{cal}/acl/{rule}", func(r *gapitest.Req) any {
		return gapitest.Error(404, "notFound", "Not Found")
	})
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}", func(r *gapitest.Req) any {
		if r.Param("cal") != "primary" || r.Query.Get("fields") != "id" {
			t.Errorf("primary lookup %s", r)
		}
		return map[string]any{"id": "me@x.com"}
	})

	var out map[string]any
	env.CallJSON("manage_calendar", map[string]any{"action": "create", "summary": "School", "description": "Homework", "timezone": "America/Chicago"}, &out)
	if cal := out["calendar"].(map[string]any); cal["calendar_id"] != "c_new@group.calendar.google.com" || out["created"] != true {
		t.Fatalf("create %v", out)
	}
	env.CallJSON("manage_calendar", map[string]any{"action": "update", "calendar_id": "c_new@group.calendar.google.com", "summary": "School 2"}, &out)
	env.CallJSON("manage_calendar", map[string]any{"action": "delete", "calendar_id": "c_new@group.calendar.google.com"}, &out)
	if out["deleted"] != true {
		t.Fatalf("delete %v", out)
	}
	env.CallJSON("manage_calendar", map[string]any{"action": "subscribe", "calendar_id": "en.usa#holiday@group.v.calendar.google.com"}, &out)
	env.CallJSON("manage_calendar", map[string]any{"action": "unsubscribe", "calendar_id": "en.usa#holiday@group.v.calendar.google.com"}, &out)
	var rules struct {
		Rules []map[string]any `json:"rules"`
	}
	env.CallJSON("manage_calendar", map[string]any{"action": "list_acl"}, &rules)
	if len(rules.Rules) != 2 || rules.Rules[1]["rule_id"] != "default" || rules.Rules[1]["scope_value"] != nil || rules.Rules[0]["scope_value"] != "me@x.com" {
		t.Fatalf("rules %v", rules)
	}
	env.CallJSON("manage_calendar", map[string]any{"action": "share", "role": "Reader", "scope_value": "friend@x.com", "send_notifications": false}, &out)
	if r := out["rule"].(map[string]any); r["rule_id"] != "user:friend@x.com" {
		t.Fatalf("share %v", out)
	}
	env.CallJSON("manage_calendar", map[string]any{"action": "update_sharing", "rule_id": "user:friend@x.com", "role": "writer"}, &out)

	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"action": "create"}, "summary is required"},
		{map[string]any{"action": "update", "calendar_id": "c@x"}, "give summary"},
		{map[string]any{"action": "delete"}, "calendar_id is required"},
		{map[string]any{"action": "delete", "calendar_id": "primary"}, "cannot be deleted"},
		{map[string]any{"action": "delete", "calendar_id": "shared@x.com"}, "use unsubscribe"},
		{map[string]any{"action": "share", "role": "editor", "scope_value": "a@b.c"}, "role must be one of"},
		{map[string]any{"action": "share", "role": "reader"}, "scope_value"},
		{map[string]any{"action": "share", "role": "reader", "scope_type": "default", "scope_value": "x"}, "must be empty"},
		{map[string]any{"action": "share", "role": "reader", "scope_type": "everyone"}, "scope_type must be one of"},
		{map[string]any{"action": "unshare"}, "rule_id is required"},
		{map[string]any{"action": "unshare", "rule_id": "user:ME@x.com"}, "owner's own access"},
		{map[string]any{"action": "unshare", "calendar_id": "c@x", "rule_id": "user:gone@x.com"}, "use action list_sharing"},
		{map[string]any{"action": "create", "summary": "x", "timezone": "Moon/Base"}, "unknown time zone"},
		{map[string]any{"action": "rename"}, "action must be one of"},
	} {
		if msg := env.CallErr("manage_calendar", c.args); !strings.Contains(msg, c.want) {
			t.Fatalf("%v: %s", c.args, msg)
		}
	}
}

func TestQueryFreeBusy(t *testing.T) {
	env := newEnv(t)
	zoneOf(env, "America/New_York")
	env.Fake.On("POST", gapi.Calendar, "/freeBusy", func(r *gapitest.Req) any {
		b := r.BodyMap()
		if b["timeMin"] != "2026-10-20T08:00:00-04:00" || b["timeMax"] != "2026-10-20T18:00:00-04:00" || b["timeZone"] != "America/New_York" ||
			jsonOf(b["items"]) != `[{"id":"primary"},{"id":"friend@x.com"},{"id":"nobody@x.com"}]` || b["calendarExpansionMax"] != 50.0 {
			t.Errorf("freebusy %s", r.Body)
		}
		return map[string]any{"timeMin": b["timeMin"], "timeMax": b["timeMax"], "calendars": map[string]any{
			"nobody@x.com": map[string]any{"errors": []map[string]any{{"domain": "global", "reason": "notFound"}}},
			"friend@x.com": map[string]any{"busy": []map[string]any{{"start": "2026-10-20T12:00:00-04:00", "end": "2026-10-20T13:00:00-04:00"}}},
			"primary":      map[string]any{"busy": []map[string]any{{"start": "2026-10-20T09:00:00-04:00", "end": "2026-10-20T10:00:00-04:00"}}},
		}}
	})
	var out struct {
		TimeZone  string           `json:"time_zone"`
		Calendars []map[string]any `json:"calendars"`
		Free      []period         `json:"free_slots"`
		FreeNote  string           `json:"free_slots_note"`
	}
	env.CallJSON("query_freebusy", map[string]any{"time_min": "2026-10-20T08:00", "time_max": "2026-10-20T18:00",
		"calendar_ids": "primary, friend@x.com, nobody@x.com", "calendar_expansion_max": 99}, &out)
	if out.TimeZone != "America/New_York" || len(out.Calendars) != 3 || out.Calendars[0]["calendar_id"] != "primary" || out.Calendars[1]["calendar_id"] != "friend@x.com" {
		t.Fatalf("calendars %+v", out)
	}
	if !strings.Contains(out.Calendars[2]["error"].(string), "notFound") || out.FreeNote == "" {
		t.Fatalf("error calendar %+v", out)
	}
	want := []period{{"2026-10-20T08:00:00-04:00", "2026-10-20T09:00:00-04:00"}, {"2026-10-20T10:00:00-04:00", "2026-10-20T12:00:00-04:00"},
		{"2026-10-20T13:00:00-04:00", "2026-10-20T18:00:00-04:00"}}
	if jsonOf(out.Free) != jsonOf(want) {
		t.Fatalf("free %v", out.Free)
	}
	// The primary zone was looked up once and reused.
	if n := len(env.Fake.Find("GET", gapi.Calendar, "/calendars/primary")); n != 1 {
		t.Fatalf("zone lookups: %d", n)
	}
	if msg := env.CallErr("query_freebusy", map[string]any{"time_min": "2026-10-20"}); !strings.Contains(msg, "time_max is required") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("query_freebusy", map[string]any{"time_min": "2026-10-21", "time_max": "2026-10-20"}); !strings.Contains(msg, "must be after") {
		t.Fatal(msg)
	}
}

func TestOutOfOffice(t *testing.T) {
	env := newEnv(t)
	zoneOf(env, "America/New_York")
	var created, patched *gapitest.Req
	env.Fake.On("POST", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		created = r
		return echoEvent(r, "ooo1")
	})
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		if r.Query.Get("eventTypes") != "outOfOffice" || r.Query.Get("singleEvents") != "true" || r.Query.Get("timeMin") != "2026-10-14T15:04:05Z" ||
			r.Query.Get("maxResults") != "25" || !strings.Contains(r.Query.Get("fields"), "outOfOfficeProperties") {
			t.Errorf("list %s", r)
		}
		return map[string]any{"timeZone": "America/New_York", "items": []map[string]any{{"id": "ooo1", "summary": "Vacation", "eventType": "outOfOffice",
			"start": map[string]any{"dateTime": "2026-10-20T00:00:00-04:00"}, "end": map[string]any{"dateTime": "2026-10-23T00:00:00-04:00"},
			"outOfOfficeProperties": map[string]any{"autoDeclineMode": "declineOnlyNewConflictingInvitations", "declineMessage": "Away"}}}}
	})
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		if r.Param("id") == "regular" {
			return map[string]any{"id": "regular", "summary": "Class", "eventType": "default"}
		}
		return map[string]any{"id": r.Param("id"), "eventType": "outOfOffice",
			"outOfOfficeProperties": map[string]any{"autoDeclineMode": "declineNone", "declineMessage": "old"}}
	})
	env.Fake.On("PATCH", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		patched = r
		return echoEvent(r, r.Param("id"))
	})
	env.Fake.On("DELETE", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any { return nil })

	var out map[string]any
	env.CallJSON("manage_out_of_office", map[string]any{"action": "create", "start_time": "2026-10-20", "end_time": "2026-10-23", "decline_message": "Away"}, &out)
	b := body(t, created)
	if b["eventType"] != "outOfOffice" || b["summary"] != "Out of Office" || b["transparency"] != "opaque" ||
		jsonOf(b["start"]) != `{"dateTime":"2026-10-20T00:00:00","timeZone":"America/New_York"}` ||
		jsonOf(b["outOfOfficeProperties"]) != `{"autoDeclineMode":"declineAllConflictingInvitations","declineMessage":"Away"}` {
		t.Fatalf("create %v", b)
	}
	if e := out["event"].(map[string]any); e["auto_decline_mode"] != "declineAllConflictingInvitations" || e["decline_message"] != "Away" {
		t.Fatalf("create out %v", out)
	}

	var list struct {
		Events []map[string]any `json:"events"`
	}
	env.CallJSON("manage_out_of_office", map[string]any{"action": "list"}, &list)
	if len(list.Events) != 1 || list.Events[0]["auto_decline_mode"] != "declineOnlyNewConflictingInvitations" || list.Events[0]["weekday"] != "Tuesday" {
		t.Fatalf("list %v", list)
	}

	env.CallJSON("manage_out_of_office", map[string]any{"action": "update", "event_id": "ooo1", "auto_decline_mode": "declineAllConflictingInvitations"}, &out)
	if string(patched.Body) != `{"outOfOfficeProperties":{"autoDeclineMode":"declineAllConflictingInvitations","declineMessage":"old"}}` {
		t.Fatalf("update %s", patched.Body)
	}
	env.CallJSON("manage_out_of_office", map[string]any{"action": "delete", "event_id": "ooo1"}, &out)
	if out["deleted"] != true {
		t.Fatalf("delete %v", out)
	}

	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"action": "delete", "event_id": "regular"}, "has type default, not outOfOffice"},
		{map[string]any{"action": "create", "start_time": "2026-10-20"}, "end_time is required"},
		{map[string]any{"action": "create", "start_time": "2026-10-20", "end_time": "2026-10-20"}, "one full day on 2026-10-20 ends 2026-10-21"},
		{map[string]any{"action": "create", "start_time": "2026-10-20", "end_time": "2026-10-21", "auto_decline_mode": "all"}, "auto_decline_mode must be one of"},
		{map[string]any{"action": "create", "start_time": "2026-10-20", "end_time": "2026-10-21", "chat_status": "available"}, "does not take chat_status"},
		{map[string]any{"action": "update", "event_id": "ooo1"}, "at least one field"},
		{map[string]any{"action": "list", "page_token": "p"}, "page_token needs time_min"},
	} {
		if msg := env.CallErr("manage_out_of_office", c.args); !strings.Contains(msg, c.want) {
			t.Fatalf("%v: %s", c.args, msg)
		}
	}
	// Deleting a regular event through this tool never reached DELETE.
	if n := len(env.Fake.Find("DELETE", gapi.Calendar, "/calendars/primary/events/regular")); n != 0 {
		t.Fatal("regular event deleted")
	}
}

func TestFocusTime(t *testing.T) {
	env := newEnv(t)
	var created *gapitest.Req
	env.Fake.On("POST", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		created = r
		return echoEvent(r, "ft1")
	})
	var out map[string]any
	env.CallJSON("manage_focus_time", map[string]any{"action": "create", "start_time": "2026-10-20T09:00:00-04:00", "end_time": "2026-10-20T11:00:00-04:00",
		"description": "Essay", "recurrence": []string{"FREQ=WEEKLY;BYDAY=TU"}, "timezone": "America/New_York"}, &out)
	b := body(t, created)
	if b["eventType"] != "focusTime" || b["summary"] != "Focus Time" || b["description"] != "Essay" ||
		jsonOf(b["focusTimeProperties"]) != `{"autoDeclineMode":"declineAllConflictingInvitations","chatStatus":"doNotDisturb","declineMessage":""}` ||
		jsonOf(b["recurrence"]) != `["RRULE:FREQ=WEEKLY;BYDAY=TU"]` || jsonOf(b["start"]) != `{"dateTime":"2026-10-20T09:00:00-04:00","timeZone":"America/New_York"}` {
		t.Fatalf("create %v", b)
	}
	if e := out["event"].(map[string]any); e["chat_status"] != "doNotDisturb" || e["description"] != "Essay" {
		t.Fatalf("out %v", out)
	}
	if msg := env.CallErr("manage_focus_time", map[string]any{"action": "create", "start_time": "2026-10-20T09:00Z", "end_time": "2026-10-20T10:00Z", "chat_status": "busy"}); !strings.Contains(msg, "chat_status must be one of") {
		t.Fatal(msg)
	}
}

// query_freebusy is a POST that only reads: it is marked ReadOnly, so the
// bridge treats it as a read (bridge.Fresh) rather than as a write whose
// result is kept for a retry.
func TestQueryFreeBusyIsReadOnly(t *testing.T) {
	env := wstest.New(t)
	fr := &flakyRPC{inner: env.Fake}
	d := env.Deps
	d.RPC = fr
	env.Register(New(d))
	env.Fake.On("POST", gapi.Calendar, "/freeBusy", func(r *gapitest.Req) any {
		return map[string]any{"calendars": map[string]any{"primary": map[string]any{"busy": []any{}}}}
	})
	var got []*gapi.Request
	fr.set(func(_ context.Context, r *gapi.Request) error { got = append(got, r); return nil }, nil)
	env.CallJSON("query_freebusy", map[string]any{"time_min": "2026-10-20T08:00:00Z", "time_max": "2026-10-20T18:00:00Z", "timezone": "UTC"}, nil)
	if len(got) != 1 || got[0].Method != "POST" || got[0].Path != "/freeBusy" || !got[0].ReadOnly {
		t.Fatalf("requests %+v", got)
	}
}

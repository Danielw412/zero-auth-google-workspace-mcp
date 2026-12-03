package calendar

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/bridge"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

// flakyRPC sits between the service and the fake: it can fail a request
// before it is sent, or lose the answer after Google applied it, and it
// refuses requests made with a finished context (like a real transport).
type flakyRPC struct {
	inner *gapitest.Fake
	mu    sync.Mutex
	// before and after return an error to fail the request without sending
	// it, or after it reached Google (the answer is lost).
	before, after func(ctx context.Context, r *gapi.Request) error
	canceled      []string // requests attempted with a finished context
}

func (f *flakyRPC) Mode() string { return "flaky" }

func (f *flakyRPC) Call(ctx context.Context, method string, params any, maxBytes int64) (*bridge.RPCResult, error) {
	var req *gapi.Request
	if m, ok := params.(map[string]any); ok {
		req, _ = m["request"].(*gapi.Request)
	}
	f.mu.Lock()
	before, after := f.before, f.after
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		if req != nil {
			f.mu.Lock()
			f.canceled = append(f.canceled, req.Method+" "+req.Path)
			f.mu.Unlock()
		}
		return nil, err
	}
	if req != nil && before != nil {
		if err := before(ctx, req); err != nil {
			return nil, err
		}
	}
	res, err := f.inner.Call(ctx, method, params, maxBytes)
	if err == nil && req != nil && after != nil {
		if e := after(ctx, req); e != nil {
			return nil, e
		}
	}
	return res, err
}

func (f *flakyRPC) set(before, after func(ctx context.Context, r *gapi.Request) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.before, f.after = before, after
}

// failOnce fails the first request matching method and path prefix.
func failOnce(method, pathPrefix string, err error) func(context.Context, *gapi.Request) error {
	var mu sync.Mutex
	done := false
	return func(_ context.Context, r *gapi.Request) error {
		mu.Lock()
		defer mu.Unlock()
		if !done && r.Method == method && strings.HasPrefix(r.Path, pathPrefix) {
			done = true
			return err
		}
		return nil
	}
}

// seriesCal is a fake calendar holding the weekly series "ser" (Wednesdays
// 09:00-10:30 New York from 2026-10-07) and whatever is inserted, with the
// Google behaviour a split depends on: custom IDs, 409 for a taken ID
// (deleted events keep theirs), and occurrences that vanish once the series
// ends before them.
type seriesCal struct {
	mu        sync.Mutex
	events    map[string]map[string]any
	inserts   int
	failPatch int // HTTP status for the next PATCH of "ser"
}

const splitInstance = "ser_20261021T130000Z"

var weeklySeries = map[string]any{"id": "ser", "etag": "x", "iCalUID": "ser@google.com", "summary": "Lab", "location": "Room 1",
	"start":      map[string]any{"dateTime": "2026-10-07T09:00:00-04:00", "timeZone": "America/New_York"},
	"end":        map[string]any{"dateTime": "2026-10-07T10:30:00-04:00", "timeZone": "America/New_York"},
	"recurrence": []any{"RRULE:FREQ=WEEKLY;BYDAY=WE"},
	"organizer":  map[string]any{"email": "me@x.com", "self": true},
	"attendees":  []any{map[string]any{"email": "a@x.com"}}}

func clone(m map[string]any) map[string]any {
	var out map[string]any
	b, _ := json.Marshal(m)
	_ = json.Unmarshal(b, &out)
	return out
}

func newSplitEnv(t *testing.T) (*wstest.Env, *flakyRPC, *seriesCal) {
	env := wstest.New(t)
	fr := &flakyRPC{inner: env.Fake}
	d := env.Deps
	d.RPC = fr
	env.Register(New(d))
	zoneOf(env, "America/New_York")
	c := &seriesCal{events: map[string]map[string]any{"ser": clone(weeklySeries)}}
	notFound := gapitest.Error(404, "notFound", "Not Found")
	env.Fake.On("GET", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		c.mu.Lock()
		defer c.mu.Unlock()
		id := r.Param("id")
		if id == splitInstance {
			rec := jsonOf(c.events["ser"]["recurrence"])
			if i := strings.Index(rec, "UNTIL="); i >= 0 && rec[i+6:i+22] < "20261021T130000Z" {
				return notFound // the series ends before this occurrence
			}
			return map[string]any{"id": id, "status": "confirmed", "recurringEventId": "ser",
				"originalStartTime": map[string]any{"dateTime": "2026-10-21T09:00:00-04:00", "timeZone": "America/New_York"}}
		}
		if e, ok := c.events[id]; ok {
			return clone(e)
		}
		return notFound
	})
	env.Fake.On("POST", gapi.Calendar, "/calendars/{cal}/events", func(r *gapitest.Req) any {
		c.mu.Lock()
		defer c.mu.Unlock()
		b := r.BodyMap()
		id, _ := b["id"].(string)
		if _, taken := c.events[id]; taken {
			return gapitest.Error(409, "duplicate", "The requested identifier already exists.")
		}
		if b["start"] == nil || b["end"] == nil {
			return gapitest.Error(400, "required", "Missing start or end")
		}
		c.inserts++
		b["status"] = "confirmed"
		b["htmlLink"] = "https://www.google.com/calendar/event?eid=" + id
		c.events[id] = b
		return clone(b)
	})
	env.Fake.On("PATCH", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		c.mu.Lock()
		defer c.mu.Unlock()
		id := r.Param("id")
		e, ok := c.events[id]
		if !ok {
			return notFound
		}
		if id == "ser" && c.failPatch != 0 {
			st := c.failPatch
			c.failPatch = 0
			return gapitest.Error(st, "forbidden", "The user cannot change this event")
		}
		for k, v := range r.BodyMap() {
			if k == "extendedProperties" {
				priv, _ := e["extendedProperties"].(map[string]any)
				if priv == nil {
					priv = map[string]any{"private": map[string]any{}}
					e["extendedProperties"] = priv
				}
				for pk, pv := range v.(map[string]any)["private"].(map[string]any) {
					priv["private"].(map[string]any)[pk] = pv
				}
				continue
			}
			e[k] = v
		}
		return clone(e)
	})
	env.Fake.On("DELETE", gapi.Calendar, "/calendars/{cal}/events/{id}", func(r *gapitest.Req) any {
		c.mu.Lock()
		defer c.mu.Unlock()
		if e, ok := c.events[r.Param("id")]; ok {
			e["status"] = "cancelled" // Google keeps the ID of a deleted event
			return nil
		}
		return notFound
	})
	return env, fr, c
}

func (c *seriesCal) recurrence() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return jsonOf(c.events["ser"]["recurrence"])
}

func (c *seriesCal) event(id string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return clone(c.events[id])
}

func (c *seriesCal) live() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ids []string
	for id, e := range c.events {
		if id != "ser" && e["status"] != "cancelled" {
			ids = append(ids, id)
		}
	}
	return ids
}

const truncatedRule = `["RRULE:FREQ=WEEKLY;BYDAY=WE;UNTIL=20261021T125959Z"]`

var (
	cut0 = replacementID("ser", cutPoint{at: mustTime("2026-10-21T13:00:00Z")}, 0)
	cut1 = replacementID("ser", cutPoint{at: mustTime("2026-10-21T13:00:00Z")}, 1)
)

func splitArgs(kv ...any) map[string]any {
	m := map[string]any{"action": "update", "event_id": splitInstance, "this_and_following": true}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

func TestReplacementIDIsStableBase32Hex(t *testing.T) {
	if len(cut0) != 32 || cut0 == cut1 || strings.Trim(cut0, "0123456789abcdefghijklmnopqrstuv") != "" {
		t.Fatalf("ids %q %q", cut0, cut1)
	}
	sid, cut, ok := parseInstanceID(splitInstance)
	if !ok || sid != "ser" || replacementID(sid, cut, 0) != cut0 {
		t.Fatalf("instance id parse %q %v %v", sid, cut, ok)
	}
	if sid, cut, ok := parseInstanceID("day_20261021"); !ok || sid != "day" || cut.date != "2026-10-21" {
		t.Fatalf("all-day instance id %q %v %v", sid, cut, ok)
	}
	for _, bad := range []string{"ser", "ser_R20261021T130000", "_20261021"} {
		if _, _, ok := parseInstanceID(bad); ok {
			t.Fatalf("%q parsed as an instance", bad)
		}
	}
	c := cutPoint{at: mustTime("2026-10-21T13:00:00Z")}
	if !endsBefore([]string{"RRULE:FREQ=WEEKLY;UNTIL=20261021T125959Z", "EXDATE:20261014T130000Z"}, c) ||
		endsBefore([]string{"RRULE:FREQ=WEEKLY;UNTIL=20261021T130000Z"}, c) || endsBefore([]string{"RRULE:FREQ=WEEKLY"}, c) || endsBefore(nil, c) {
		t.Fatal("endsBefore")
	}
}

// Moving a timed series with RFC 3339 times and no timezone keeps the
// series' named zone (required for a recurring event), and the new series is
// inserted before the old one is ended.
func TestSplitKeepsTimeZoneAndInsertsFirst(t *testing.T) {
	env, _, c := newSplitEnv(t)
	var out map[string]any
	env.CallJSON("manage_event", splitArgs("start_time", "2026-10-21T14:00:00Z", "end_time", "2026-10-21T15:30:00Z", "send_updates", "none"), &out)
	n := c.event(cut0)
	if jsonOf(n["start"]) != `{"dateTime":"2026-10-21T10:00:00-04:00","timeZone":"America/New_York"}` ||
		jsonOf(n["end"]) != `{"dateTime":"2026-10-21T11:30:00-04:00","timeZone":"America/New_York"}` ||
		jsonOf(n["recurrence"]) != `["RRULE:FREQ=WEEKLY;BYDAY=WE"]` || n["summary"] != "Lab" {
		t.Fatalf("new series %v", n)
	}
	if c.recurrence() != truncatedRule {
		t.Fatalf("old series %s", c.recurrence())
	}
	var order []string
	for _, r := range env.Fake.Requests() {
		if r.Method != "GET" {
			order = append(order, r.Method+" "+r.Path)
		}
	}
	if jsonOf(order) != `["POST /calendars/primary/events","PATCH /calendars/primary/events/ser"]` {
		t.Fatalf("write order %v", order)
	}
	if out["previous_series_id"] != "ser" || jsonOf(out["previous_series_recurrence"]) != truncatedRule || out["resumed"] != nil {
		t.Fatalf("out %v", out)
	}
	// Running the same call again changes nothing and creates nothing.
	env.CallJSON("manage_event", splitArgs("start_time", "2026-10-21T14:00:00Z", "end_time", "2026-10-21T15:30:00Z", "send_updates", "none"), &out)
	if out["resumed"] != true || c.inserts != 1 || len(c.live()) != 1 || c.recurrence() != truncatedRule {
		t.Fatalf("repeat: %v inserts=%d", out, c.inserts)
	}

	// A new series that cannot be valid is refused before anything is written.
	env2, _, c2 := newSplitEnv(t)
	if msg := env2.CallErr("manage_event", splitArgs("end_time", "2026-10-21")); !strings.Contains(msg, "both dates") {
		t.Fatal(msg)
	}
	if msg := env2.CallErr("manage_event", splitArgs("end_time", "2026-10-21T08:00")); !strings.Contains(msg, "before it starts") {
		t.Fatal(msg)
	}
	if c2.inserts != 0 || c2.recurrence() != `["RRULE:FREQ=WEEKLY;BYDAY=WE"]` {
		t.Fatal("series changed by a refused split")
	}
}

// The insert reaches Google but the caller's context ends before the answer:
// checking and finishing use a fresh context, so the split completes.
func TestSplitInsertAnswerLostWithCanceledContext(t *testing.T) {
	env, fr, c := newSplitEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fr.set(nil, func(_ context.Context, r *gapi.Request) error {
		if r.Method == "POST" {
			cancel()
			return context.Canceled
		}
		return nil
	})
	raw, _ := json.Marshal(splitArgs("location", "Room 2"))
	out, err := env.Tool("manage_event").Run(ctx, raw)
	if err != nil {
		t.Fatalf("split failed: %v", err)
	}
	if len(fr.canceled) != 0 {
		t.Fatalf("requests sent with the canceled context: %v", fr.canceled)
	}
	if c.recurrence() != truncatedRule || c.event(cut0)["location"] != "Room 2" || c.inserts != 1 {
		t.Fatalf("state: %s %v", c.recurrence(), c.event(cut0))
	}
	if text, err := mcp.JSONText(out); err != nil || !strings.Contains(text, `"this_and_following":true`) {
		t.Fatalf("out %s %v", text, err)
	}
}

// An insert that never arrived leaves everything unchanged and says so; the
// same call then succeeds.
func TestSplitInsertNotApplied(t *testing.T) {
	env, fr, c := newSplitEnv(t)
	fr.set(failOnce("POST", "/calendars/", bridge.FetchError("Apps Script is still running api.request")), nil)
	msg := env.CallErr("manage_event", splitArgs("location", "Room 2"))
	if !strings.Contains(msg, "Nothing was changed") || !strings.Contains(msg, "run the same call again") {
		t.Fatal(msg)
	}
	if c.inserts != 0 || c.recurrence() != `["RRULE:FREQ=WEEKLY;BYDAY=WE"]` {
		t.Fatal("series changed")
	}
	env.CallJSON("manage_event", splitArgs("location", "Room 2"), nil)
	if c.inserts != 1 || c.recurrence() != truncatedRule {
		t.Fatalf("retry: inserts=%d %s", c.inserts, c.recurrence())
	}

	// Google refusing the insert changes nothing either.
	env3, fr3, c3 := newSplitEnv(t)
	fr3.set(failOnce("POST", "/calendars/", &gapi.Error{API: gapi.Calendar, Status: 400, Reason: "invalid", Message: "Invalid recurrence rule"}), nil)
	if msg := env3.CallErr("manage_event", splitArgs("location", "Room 2")); !strings.Contains(msg, "Invalid recurrence rule") || !strings.Contains(msg, "Nothing was changed") {
		t.Fatal(msg)
	}
	if len(env3.Fake.Find("PATCH", gapi.Calendar, "/")) != 0 || c3.inserts != 0 {
		t.Fatal("series changed after a refused insert")
	}
}

// Ending the old series fails after the new one exists: the error says so,
// and running the same call again finishes without a second insert.
func TestSplitEndingOldSeriesFails(t *testing.T) {
	env, _, c := newSplitEnv(t)
	c.failPatch = 403
	msg := env.CallErr("manage_event", splitArgs("location", "Room 2"))
	for _, want := range []string{cut0, "could not be ended", "Run the same call again", "delete event"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q: %s", want, msg)
		}
	}
	if c.recurrence() != `["RRULE:FREQ=WEEKLY;BYDAY=WE"]` || len(c.live()) != 1 {
		t.Fatal("unexpected state")
	}
	var out map[string]any
	env.CallJSON("manage_event", splitArgs("location", "Room 2"), &out)
	if out["resumed"] != true || c.inserts != 1 || c.recurrence() != truncatedRule || len(c.live()) != 1 {
		t.Fatalf("retry: %v inserts=%d %s", out, c.inserts, c.recurrence())
	}
	if ev := out["event"].(map[string]any); ev["event_id"] != cut0 {
		t.Fatalf("event %v", ev)
	}
}

// The old series is ended but the answer is lost: a read-back confirms it.
// When the read-back fails too, the error says the state is unknown, and the
// same call then confirms the split without writing again.
func TestSplitEndingAnswerLost(t *testing.T) {
	lost := errors.New("relay: connection reset")
	env, fr, c := newSplitEnv(t)
	fr.set(nil, failOnce("PATCH", "/calendars/primary/events/ser", lost))
	var out map[string]any
	env.CallJSON("manage_event", splitArgs("location", "Room 2"), &out)
	if c.recurrence() != truncatedRule || jsonOf(out["previous_series_recurrence"]) != truncatedRule {
		t.Fatalf("out %v", out)
	}

	env, fr, c = newSplitEnv(t)
	readBack := func(_ context.Context, r *gapi.Request) error {
		if r.Method == "GET" && r.Path == "/calendars/primary/events/ser" && r.Query.Get("fields") == "recurrence" {
			return lost
		}
		return nil
	}
	fr.set(readBack, failOnce("PATCH", "/calendars/primary/events/ser", lost))
	msg := env.CallErr("manage_event", splitArgs("location", "Room 2"))
	if !strings.Contains(msg, "unknown whether series") || !strings.Contains(msg, cut0) {
		t.Fatal(msg)
	}
	fr.set(nil, nil)
	patches := len(env.Fake.Find("PATCH", gapi.Calendar, "/"))
	env.CallJSON("manage_event", splitArgs("location", "Room 2"), &out)
	if out["resumed"] != true || c.inserts != 1 || len(env.Fake.Find("PATCH", gapi.Calendar, "/")) != patches {
		t.Fatalf("resume wrote again: %v", out)
	}
	if ev := out["event"].(map[string]any); ev["event_id"] != cut0 || ev["location"] != "Room 2" {
		t.Fatalf("event %v", ev)
	}
	// An occurrence that is gone with no new series is explained.
	env.Fake.Reset()
	c.mu.Lock()
	delete(c.events, cut0)
	c.mu.Unlock()
	if msg := env.CallErr("manage_event", splitArgs("location", "Room 2")); !strings.Contains(msg, "no longer part of series") {
		t.Fatal(msg)
	}
}

// After a failed split was undone by deleting the new series, the deleted
// event keeps its ID; the next run uses the next derived ID.
func TestSplitAfterDeletedNewSeries(t *testing.T) {
	env, _, c := newSplitEnv(t)
	c.failPatch = 403
	env.CallErr("manage_event", splitArgs("location", "Room 2"))
	env.CallJSON("manage_event", map[string]any{"action": "delete", "event_id": cut0, "send_updates": "none"}, nil)
	var out map[string]any
	env.CallJSON("manage_event", splitArgs("location", "Room 2"), &out)
	if live := c.live(); len(live) != 1 || live[0] != cut1 || c.recurrence() != truncatedRule || out["resumed"] != nil {
		t.Fatalf("live %v, %s, %v", live, c.recurrence(), out)
	}
}

// A repeated call with other changes applies them to the new series an
// earlier run created.
func TestSplitResumeAppliesNewChanges(t *testing.T) {
	env, _, c := newSplitEnv(t)
	c.failPatch = 403
	env.CallErr("manage_event", splitArgs("location", "Room 2"))
	var out map[string]any
	env.CallJSON("manage_event", splitArgs("location", "Room 3", "start_time", "2026-10-21T10:00", "end_time", "2026-10-21T11:00"), &out)
	n := c.event(cut0)
	if n["location"] != "Room 3" || jsonOf(n["start"]) != `{"date":null,"dateTime":"2026-10-21T10:00:00","timeZone":"America/New_York"}` ||
		c.inserts != 1 || c.recurrence() != truncatedRule || out["resumed"] != true {
		t.Fatalf("new series %v, out %v", n, out)
	}
	priv := n["extendedProperties"].(map[string]any)["private"].(map[string]any)
	if priv[splitMarker] == "" || priv[splitMarker] == changesFingerprint(map[string]any{"location": "Room 2"}) {
		t.Fatalf("marker %v", priv)
	}
}

func mustTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

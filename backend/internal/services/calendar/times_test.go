package calendar

import (
	"encoding/base64"
	"reflect"
	"strings"
	"testing"
	"time"
)

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := loadZone(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestParseTimeKinds(t *testing.T) {
	cases := []struct {
		in   string
		kind timeKind
		want string // rfc3339 in UTC for instants, wall clock otherwise
	}{
		{"2026-10-20", kindDate, "2026-10-20T00:00:00"},
		{" '2026-10-20' ", kindDate, "2026-10-20T00:00:00"},
		{"2026-10-20T09:00", kindLocal, "2026-10-20T09:00:00"},
		{"2026-10-20T09:00:30", kindLocal, "2026-10-20T09:00:30"},
		{"2026-10-20 09:00", kindLocal, "2026-10-20T09:00:00"},
		{"2026-10-20t09:00:00.250", kindLocal, "2026-10-20T09:00:00"},
		{`"2026-10-20T09:00:00Z"`, kindInstant, "2026-10-20T09:00:00Z"},
		{"2026-10-20T09:00:00z", kindInstant, "2026-10-20T09:00:00Z"},
		{"2026-10-20T09:00:00-04:00", kindInstant, "2026-10-20T13:00:00Z"},
		{"2026-10-20T09:00-04:00", kindInstant, "2026-10-20T13:00:00Z"},
		{"2026-10-20T09:00:00+0530", kindInstant, "2026-10-20T03:30:00Z"},
		{"2026-10-20T09:00:00.5+02:00", kindInstant, "2026-10-20T07:00:00Z"},
	}
	for _, c := range cases {
		got, err := parseTime("time_min", c.in)
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if got.kind != c.kind {
			t.Fatalf("%q: kind %d, want %d", c.in, got.kind, c.kind)
		}
		s := got.wall()
		if got.kind == kindInstant {
			s = got.t.UTC().Format(time.RFC3339)
		}
		if s != c.want {
			t.Fatalf("%q: got %s, want %s", c.in, s, c.want)
		}
	}
	for _, bad := range []string{"tomorrow", "2026-13-01", "2026-02-30", "10/20/2026", "2026-10-20T25:00", ""} {
		if _, err := parseTime("time_min", bad); err == nil {
			t.Fatalf("%q: want error", bad)
		}
	}
	if p, err := optTime("x", "  "); p != nil || err != nil {
		t.Fatalf("optTime blank: %v %v", p, err)
	}
}

func TestLocalTimesFollowDST(t *testing.T) {
	ny := mustZone(t, "America/New_York")
	for in, want := range map[string]string{
		"2026-03-07T12:00": "2026-03-07T12:00:00-05:00", // before spring forward (Mar 8 2026)
		"2026-03-08T12:00": "2026-03-08T12:00:00-04:00", // after
		"2026-10-31T12:00": "2026-10-31T12:00:00-04:00", // before fall back (Nov 1 2026)
		"2026-11-01T12:00": "2026-11-01T12:00:00-05:00",
		"2026-11-02":       "2026-11-02T00:00:00-05:00",
	} {
		a, err := parseTime("t", in)
		if err != nil {
			t.Fatal(err)
		}
		if got := a.rfc3339(ny); got != want {
			t.Fatalf("%s: got %s, want %s", in, got, want)
		}
	}
	// 02:30 does not exist on Mar 8 2026 in New York: Go moves it by the jump.
	gap, _ := parseTime("t", "2026-03-08T02:30")
	if h := gap.at(ny).Hour(); h != 3 && h != 1 {
		t.Fatalf("gap time resolved to hour %d", h)
	}
	// Instants keep their instant whatever the zone.
	inst, _ := parseTime("t", "2026-07-01T12:00:00Z")
	if got := inst.rfc3339(ny); got != "2026-07-01T12:00:00Z" {
		t.Fatalf("instant: %s", got)
	}
	london := mustZone(t, "Europe/London")
	d, _ := parseTime("t", "2026-07-01")
	if got := d.rfc3339(london); got != "2026-07-01T00:00:00+01:00" {
		t.Fatalf("london summer midnight: %s", got)
	}
}

func TestLoadZone(t *testing.T) {
	for _, bad := range []string{"", "Local", "Mars/Olympus", "EST5EDT/../x"} {
		if _, err := loadZone(bad); err == nil {
			t.Fatalf("%q: want error", bad)
		}
	}
	if _, err := loadZone("Asia/Kolkata"); err != nil {
		t.Fatal(err)
	}
}

func TestBoundaries(t *testing.T) {
	ny := mustZone(t, "America/New_York")
	date, _ := parseTime("t", "2026-10-20")
	local, _ := parseTime("t", "2026-10-20T09:00")
	inst, _ := parseTime("t", "2026-10-20T13:00:00Z")

	check := func(name string, got, want map[string]any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
	}
	check("date", eventBoundary(date, "America/New_York", ny), map[string]any{"date": "2026-10-20"})
	check("local", eventBoundary(local, "America/New_York", ny), map[string]any{"dateTime": "2026-10-20T09:00:00", "timeZone": "America/New_York"})
	check("instant in zone", eventBoundary(inst, "America/New_York", ny), map[string]any{"dateTime": "2026-10-20T09:00:00-04:00", "timeZone": "America/New_York"})
	check("instant", eventBoundary(inst, "", nil), map[string]any{"dateTime": "2026-10-20T13:00:00Z"})
	check("patch date", patchBoundary(date, "", nil), map[string]any{"date": "2026-10-20", "dateTime": nil, "timeZone": nil})
	check("patch local", patchBoundary(local, "America/New_York", ny), map[string]any{"dateTime": "2026-10-20T09:00:00", "timeZone": "America/New_York", "date": nil})
	check("status date", statusBoundary(date, "America/New_York", ny), map[string]any{"dateTime": "2026-10-20T00:00:00", "timeZone": "America/New_York"})
}

func TestCheckSpan(t *testing.T) {
	p := func(s string) timeArg {
		a, err := parseTime("t", s)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	// All-day: same date means one day; the end moves to the next day.
	end, note, err := checkSpan(p("2026-10-20"), p("2026-10-20"), nil, nil)
	if err != nil || end.date() != "2026-10-21" || !strings.Contains(note, "exclusive") {
		t.Fatalf("same-day all-day: %v %q %v", end.date(), note, err)
	}
	// Month and year ends roll over correctly.
	if end, _, _ := checkSpan(p("2026-12-31"), p("2026-12-31"), nil, nil); end.date() != "2027-01-01" {
		t.Fatalf("year end: %s", end.date())
	}
	if end, note, err := checkSpan(p("2026-10-20"), p("2026-10-23"), nil, nil); err != nil || note != "" || end.date() != "2026-10-23" {
		t.Fatalf("multi-day: %s %q %v", end.date(), note, err)
	}
	if _, _, err := checkSpan(p("2026-10-20"), p("2026-10-19"), nil, nil); err == nil {
		t.Fatal("end before start accepted")
	}
	if _, _, err := checkSpan(p("2026-10-20"), p("2026-10-20T10:00"), nil, nil); err == nil || !strings.Contains(err.Error(), "both be dates") {
		t.Fatalf("mixed: %v", err)
	}
	// A flight: 13:45 in Jerusalem to 17:50 in Amsterdam is a valid span.
	jer, ams := mustZone(t, "Asia/Jerusalem"), mustZone(t, "Europe/Amsterdam")
	if _, _, err := checkSpan(p("2026-08-21T13:45"), p("2026-08-21T17:50"), jer, ams); err != nil {
		t.Fatal(err)
	}
	// 10:00 New York ends before 09:00 the same day in Los Angeles? No: 09:00 LA is 12:00 NY.
	ny, la := mustZone(t, "America/New_York"), mustZone(t, "America/Los_Angeles")
	if _, _, err := checkSpan(p("2026-10-20T10:00"), p("2026-10-20T09:00"), ny, la); err != nil {
		t.Fatalf("cross-zone: %v", err)
	}
	if _, _, err := checkSpan(p("2026-10-20T10:00"), p("2026-10-20T09:00"), ny, ny); err == nil {
		t.Fatal("end before start accepted")
	}
}

func TestTruncateRecurrence(t *testing.T) {
	got := truncateRecurrence([]string{"RRULE:FREQ=WEEKLY;BYDAY=MO,WE;COUNT=10", "EXDATE;TZID=America/New_York:20261026T090000",
		"RRULE:FREQ=DAILY;UNTIL=20271231T000000Z;INTERVAL=2"}, "20261101T125959Z")
	want := []string{"RRULE:FREQ=WEEKLY;BYDAY=MO,WE;UNTIL=20261101T125959Z", "EXDATE;TZID=America/New_York:20261026T090000",
		"RRULE:FREQ=DAILY;INTERVAL=2;UNTIL=20261101T125959Z"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestFreeSlots(t *testing.T) {
	ny := mustZone(t, "America/New_York")
	busy := []period{
		{"2026-10-20T10:00:00-04:00", "2026-10-20T11:00:00-04:00"},
		{"2026-10-20T08:00:00-04:00", "2026-10-20T09:30:00-04:00"}, // starts before the range
		{"2026-10-20T10:30:00-04:00", "2026-10-20T12:00:00-04:00"}, // overlaps
		{"2026-10-20T16:00:00-04:00", "2026-10-20T18:00:00-04:00"}, // runs past the end
	}
	got, ok := freeSlots("2026-10-20T13:00:00Z", "2026-10-20T21:00:00Z", busy, ny)
	want := []period{
		{"2026-10-20T09:30:00-04:00", "2026-10-20T10:00:00-04:00"},
		{"2026-10-20T12:00:00-04:00", "2026-10-20T16:00:00-04:00"},
	}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if got, _ := freeSlots("2026-10-20T13:00:00Z", "2026-10-20T14:00:00Z", nil, nil); len(got) != 1 || got[0].End != "2026-10-20T14:00:00Z" {
		t.Fatalf("all free: %v", got)
	}
}

func TestArgHelpers(t *testing.T) {
	link := func(eid string) string {
		return "https://www.google.com/calendar/event?eid=" + base64.RawURLEncoding.EncodeToString([]byte(eid))
	}
	for in, want := range map[string][2]string{
		"abc123": {"abc123", ""},
		link("abc123_20261020T130000Z someone@example.com"): {"abc123_20261020T130000Z", "someone@example.com"},
		// Google shortens its own calendar domains inside the eid.
		link("ev1 c_abc@g"):          {"ev1", "c_abc@group.calendar.google.com"},
		link("ev1 student@m"):        {"ev1", "student@gmail.com"},
		link("ev1 en.usa#holiday@v"): {"ev1", "en.usa#holiday@group.v.calendar.google.com"},
		link("ev1"):                  {"ev1", ""},
		link("ev1 not-a-calendar"):   {"ev1", ""},
		"https://calendar.google.com/calendar/event?action=VIEW&eid=" + base64.URLEncoding.EncodeToString([]byte("ev2 a@school.edu")) + "&tok=x": {"ev2", "a@school.edu"},
	} {
		if id, cal, err := eventIDArg(in); err != nil || id != want[0] || cal != want[1] {
			t.Fatalf("eventIDArg(%q) = %q, %q, %v; want %q", in, id, cal, err, want)
		}
	}
	for _, bad := range []string{"a/b", link("  ")} {
		if _, _, err := eventIDArg(bad); err == nil {
			t.Fatalf("bad event id %q accepted", bad)
		}
	}
	for in, want := range map[string]string{
		"":          "primary",
		" primary ": "primary",
		"en.usa#holiday@group.v.calendar.google.com":                                               "en.usa#holiday@group.v.calendar.google.com",
		"https://calendar.google.com/calendar/embed?src=c_abc%40group.calendar.google.com&ctz=UTC": "c_abc@group.calendar.google.com",
	} {
		if got, err := calendarIDArg("calendar_id", in); err != nil || got != want {
			t.Fatalf("calendarIDArg(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := calendarIDArg("calendar_id", "my calendar"); err == nil {
		t.Fatal("calendar name accepted as ID")
	}
	d := descriptionText(`Join: <a href="https://meet.google.com/abc-defg-hij">Meeting link</a><br>Bring <b>notes</b> &amp; laptop<br><a href="https://x.test/y">https://x.test/y</a>`)
	if d != "Join: Meeting link (https://meet.google.com/abc-defg-hij)\nBring notes & laptop\nhttps://x.test/y" {
		t.Fatalf("description: %q", d)
	}
	if d := descriptionText("  plain a < b text  "); d != "plain a < b text" {
		t.Fatalf("plain: %q", d)
	}
}

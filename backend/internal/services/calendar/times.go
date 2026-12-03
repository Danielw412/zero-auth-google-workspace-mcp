package calendar

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	// Embed the IANA time zone database as a fallback: Windows has no system
	// tzdata, and calendar time zones must resolve everywhere.
	_ "time/tzdata"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
)

// timeKind says how a user-supplied time was written.
type timeKind int

const (
	kindDate    timeKind = iota + 1 // 2026-10-20: a calendar date (all-day)
	kindLocal                       // 2026-10-20T09:00: a wall-clock time without zone
	kindInstant                     // 2026-10-20T09:00:00-04:00: an exact instant
)

// timeArg is a parsed time argument. For dates and local times t carries the
// written fields in UTC (they get a zone later); for instants it is the instant.
type timeArg struct {
	kind timeKind
	t    time.Time
}

var (
	instantLayouts = []string{
		time.RFC3339Nano,
		"2006-01-02T15:04Z07:00",
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04Z0700",
	}
	localLayouts = []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04",
	}
)

// normalizeTime trims whitespace and stray quotes (some clients double-encode
// strings), accepts a space between date and time, and upper-cases t/z.
func normalizeTime(v string) string {
	s := strings.TrimSpace(v)
	s = strings.TrimSpace(strings.Trim(s, `"'`))
	if len(s) > 10 && s[10] == ' ' {
		s = s[:10] + "T" + strings.TrimSpace(s[11:])
	}
	return strings.ToUpper(s)
}

// parseTime reads YYYY-MM-DD, a local date-time (2026-10-20T09:00[:00]) or an
// RFC 3339 time with offset.
func parseTime(name, v string) (timeArg, error) {
	s := normalizeTime(v)
	if s == "" {
		return timeArg{}, mcp.UserErr("%s is empty", name)
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return timeArg{kind: kindDate, t: t}, nil
	}
	for _, l := range instantLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return timeArg{kind: kindInstant, t: t}, nil
		}
	}
	for _, l := range localLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return timeArg{kind: kindLocal, t: t}, nil
		}
	}
	return timeArg{}, mcp.UserErr("%s: %q is not a date (2026-10-20), a local time (2026-10-20T09:00) or an RFC 3339 time with offset (2026-10-20T09:00:00-04:00)", name, strings.TrimSpace(v))
}

// optTime parses an optional argument (nil when empty).
func optTime(name, v string) (*timeArg, error) {
	if normalizeTime(v) == "" {
		return nil, nil
	}
	t, err := parseTime(name, v)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// needsZone reports whether the value only means something in a time zone.
func (a timeArg) needsZone() bool { return a.kind != kindInstant }

// at resolves the value to an instant, reading dates (midnight) and local
// times as wall-clock time in loc. Go picks the later offset for times that a
// daylight-saving jump skips.
func (a timeArg) at(loc *time.Location) time.Time {
	if a.kind == kindInstant {
		return a.t
	}
	if loc == nil {
		loc = time.UTC
	}
	y, m, d := a.t.Date()
	h, mi, sec := a.t.Clock()
	return time.Date(y, m, d, h, mi, sec, a.t.Nanosecond(), loc)
}

func (a timeArg) date() string { return a.t.Format("2006-01-02") }

func (a timeArg) wall() string { return a.t.Format("2006-01-02T15:04:05") }

// rfc3339 formats the resolved instant for API query parameters.
func (a timeArg) rfc3339(loc *time.Location) string {
	t := a.at(loc)
	if a.kind == kindInstant {
		return t.Format(time.RFC3339)
	}
	return t.In(loc).Format(time.RFC3339)
}

// loadZone resolves an IANA zone name with a user-facing error.
func loadZone(name string) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "local") {
		return nil, mcp.UserErr("time zone %q is not an IANA zone name such as America/New_York or Europe/London", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, mcp.UserErr("unknown time zone %q: use an IANA zone name such as America/New_York or Europe/London", name)
	}
	return loc, nil
}

// eventBoundary builds an event start/end for insert: a date for all-day
// events; wall-clock time plus zone for local times (Google resolves daylight
// saving); instants converted into the zone when one is given.
func eventBoundary(a timeArg, zone string, loc *time.Location) map[string]any {
	switch a.kind {
	case kindDate:
		return map[string]any{"date": a.date()}
	case kindLocal:
		return map[string]any{"dateTime": a.wall(), "timeZone": zone}
	}
	if zone != "" && loc != nil {
		return map[string]any{"dateTime": a.t.In(loc).Format(time.RFC3339), "timeZone": zone}
	}
	return map[string]any{"dateTime": a.t.Format(time.RFC3339)}
}

// patchBoundary is eventBoundary for a PATCH: the other representation is
// cleared, because PATCH merges the nested start/end objects and an event
// switching between all-day and timed would otherwise keep both.
func patchBoundary(a timeArg, zone string, loc *time.Location) map[string]any {
	b := eventBoundary(a, zone, loc)
	if a.kind == kindDate {
		b["dateTime"], b["timeZone"] = nil, nil
	} else {
		b["date"] = nil
	}
	return b
}

// statusBoundary builds a start/end for out-of-office and focus-time events,
// which must be date-times: a date means midnight at the start of that day.
func statusBoundary(a timeArg, zone string, loc *time.Location) map[string]any {
	if a.kind == kindDate {
		return map[string]any{"dateTime": a.date() + "T00:00:00", "timeZone": zone}
	}
	return eventBoundary(a, zone, loc)
}

// checkSpan validates an event's start and end. Both must be dates (all-day)
// or both times. All-day end dates are exclusive: an end equal to the start is
// taken to mean a one-day event and moved to the next day (with a note).
func checkSpan(start, end timeArg, startLoc, endLoc *time.Location) (timeArg, string, error) {
	if (start.kind == kindDate) != (end.kind == kindDate) {
		return end, "", mcp.UserErr("start_time and end_time must both be dates (YYYY-MM-DD, an all-day event) or both be times")
	}
	if start.kind == kindDate {
		switch {
		case end.t.Before(start.t):
			return end, "", mcp.UserErr("end_time %s is before start_time %s", end.date(), start.date())
		case end.t.Equal(start.t):
			next := timeArg{kind: kindDate, t: start.t.AddDate(0, 0, 1)}
			return next, "All-day end dates are exclusive, so end_time was set to " + next.date() + " to cover " + start.date() + ".", nil
		}
		return end, "", nil
	}
	if end.at(endLoc).Before(start.at(startLoc)) {
		return end, "", mcp.UserErr("end_time is before start_time")
	}
	return end, "", nil
}

// ---------------------------------------------------------------------------
// Calendar time zones

const zoneTTL = 30 * time.Minute

type zoneCache struct {
	mu sync.Mutex
	m  map[string]zoneEntry
}

type zoneEntry struct {
	name  string
	until time.Time
}

func (s *Service) rememberZone(calendarID, zone string) {
	if calendarID == "" || zone == "" {
		return
	}
	s.zones.mu.Lock()
	defer s.zones.mu.Unlock()
	if s.zones.m == nil {
		s.zones.m = map[string]zoneEntry{}
	}
	s.zones.m[calendarID] = zoneEntry{name: zone, until: s.Now().Add(zoneTTL)}
}

func (s *Service) cachedZone(calendarID string) string {
	s.zones.mu.Lock()
	defer s.zones.mu.Unlock()
	if e, ok := s.zones.m[calendarID]; ok && s.Now().Before(e.until) {
		return e.name
	}
	return ""
}

// calendarZone returns a calendar's IANA time zone (cached for a while).
func (s *Service) calendarZone(ctx context.Context, calendarID string) (string, *time.Location, error) {
	name := s.cachedZone(calendarID)
	if name == "" {
		var out struct {
			TimeZone string `json:"timeZone"`
		}
		err := s.API.Get(ctx, gapi.Calendar, gapi.Path("/calendars/%s", calendarID), gapi.Q("fields", "timeZone"), &out)
		if err != nil {
			var ge *gapi.Error
			if errors.As(err, &ge) {
				return "", nil, mcp.UserErr("could not read the time zone of calendar %q (needed to read dates and local times); "+
					"pass timezone or use RFC 3339 times with an offset. %s", calendarID, ge.UserFacing())
			}
			return "", nil, err
		}
		name = out.TimeZone
		if name == "" {
			name = "UTC"
		}
		s.rememberZone(calendarID, name)
	}
	loc, err := loadZone(name)
	if err != nil {
		return "", nil, err
	}
	return name, loc, nil
}

// zoneResolver picks the zone for dates and local times: the explicit
// timezone argument, else the calendar's own zone, looked up at most once and
// only when needed.
type zoneResolver struct {
	s        *Service
	ctx      context.Context
	calendar string
	explicit string

	done bool
	name string
	loc  *time.Location
	err  error
}

func (s *Service) resolver(ctx context.Context, calendarID, explicit string) *zoneResolver {
	return &zoneResolver{s: s, ctx: ctx, calendar: calendarID, explicit: strings.TrimSpace(explicit)}
}

// get returns the default zone.
func (z *zoneResolver) get() (string, *time.Location, error) {
	if !z.done {
		z.done = true
		if z.explicit != "" {
			z.name = z.explicit
			z.loc, z.err = loadZone(z.explicit)
		} else {
			z.name, z.loc, z.err = z.s.calendarZone(z.ctx, z.calendar)
		}
	}
	return z.name, z.loc, z.err
}

// pick returns the zone for one boundary: its own override, else the default
// zone when need is true, else none.
func (z *zoneResolver) pick(override string, need bool) (string, *time.Location, error) {
	if o := strings.TrimSpace(override); o != "" {
		loc, err := loadZone(o)
		return o, loc, err
	}
	if !need && z.explicit == "" {
		return "", nil, nil
	}
	return z.get()
}

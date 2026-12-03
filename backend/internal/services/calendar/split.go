package calendar

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
)

// this_and_following: split a recurring series at an instance.
//
// A new series with the changes starts at the instance and the original
// series is ended just before it. The steps are ordered so that a failure
// never loses occurrences and the same call can simply be run again:
//
//  1. The complete new series is built and checked before anything is written.
//  2. It is inserted under an ID derived from the series ID and the instance's
//     start, so a repeated call finds it instead of creating it twice.
//  3. Only then is the original series ended (its RRULEs get an UNTIL).
//
// A failure in between leaves both series (overlapping from the instance on),
// never a gap, and the error says exactly which state the series is in.

const (
	// splitFinishTimeout bounds the calls made once the new series may exist
	// (checking an uncertain insert, ending the original series). They run
	// even if the caller has given up, so a split is not left half done.
	splitFinishTimeout = 90 * time.Second
	// splitIDTries is how many derived IDs are tried when one is held by a
	// deleted event (an earlier new series that was deleted to undo a split).
	splitIDTries = 4
	// splitMarker is the private extended property recording which changes
	// the new series was created with.
	splitMarker = "mcpSplitChanges"
)

// Fields the server owns, dropped when copying a series into a new one.
var seriesServerFields = []string{"created", "creator", "etag", "hangoutLink", "htmlLink", "iCalUID", "id", "kind",
	"organizer", "sequence", "updated", "recurringEventId", "originalStartTime", "attendeesOmitted", "privateCopy", "locked"}

var splitEventFields = eventFields(false, true) + ",extendedProperties(private)"

// splitEvent is an event with the marker of the split that created it.
type splitEvent struct {
	event
	ExtendedProperties *struct {
		Private map[string]string `json:"private"`
	} `json:"extendedProperties,omitempty"`
}

func (e *splitEvent) marker() string {
	if e.ExtendedProperties == nil {
		return ""
	}
	return e.ExtendedProperties.Private[splitMarker]
}

// cutPoint is where a series is split: the original start of an instance.
type cutPoint struct {
	date string    // all-day series: 2006-01-02
	at   time.Time // timed series
}

func (c cutPoint) allDay() bool { return c.date != "" }

// key is the instance-ID form of the cut (20261021 or 20261021T130000Z).
func (c cutPoint) key() string {
	if c.allDay() {
		return strings.ReplaceAll(c.date, "-", "")
	}
	return c.at.UTC().Format("20060102T150405Z")
}

func (c cutPoint) String() string {
	if c.allDay() {
		return c.date
	}
	return c.at.Format(time.RFC3339)
}

// limit is the first moment that must no longer belong to the old series.
func (c cutPoint) limit() time.Time {
	if c.allDay() {
		d, _ := time.Parse("2006-01-02", c.date)
		return d
	}
	return c.at
}

// until is the RRULE UNTIL value that ends a series just before the cut.
func (c cutPoint) until() string {
	if c.allDay() {
		return c.limit().AddDate(0, 0, -1).Format("20060102")
	}
	return c.at.Add(-time.Second).UTC().Format("20060102T150405Z")
}

func cutFrom(t *eventTime) (cutPoint, bool) {
	if t == nil {
		return cutPoint{}, false
	}
	if t.Date != "" {
		_, err := time.Parse("2006-01-02", t.Date)
		return cutPoint{date: t.Date}, err == nil
	}
	at, err := time.Parse(time.RFC3339, t.DateTime)
	return cutPoint{at: at}, err == nil
}

// parseInstanceID splits an occurrence ID "<seriesId>_<start>", with start
// 20261021 (all-day) or 20261021T130000Z, the form Google gives occurrences.
func parseInstanceID(id string) (seriesID string, cut cutPoint, ok bool) {
	i := strings.LastIndex(id, "_")
	if i <= 0 {
		return "", cutPoint{}, false
	}
	suffix := id[i+1:]
	if len(suffix) == 8 {
		if d, err := time.Parse("20060102", suffix); err == nil {
			return id[:i], cutPoint{date: d.Format("2006-01-02")}, true
		}
	}
	if len(suffix) == 16 {
		if t, err := time.Parse("20060102T150405Z", suffix); err == nil {
			return id[:i], cutPoint{at: t}, true
		}
	}
	return "", cutPoint{}, false
}

// replacementID derives the ID of the new series from the series and the cut
// (try n after earlier IDs turned out to be held by deleted events). Event IDs
// use base32hex characters (a-v, 0-9).
func replacementID(seriesID string, cut cutPoint, n int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("gws-mcp this_and_following\x00%s\x00%s\x00%d", seriesID, cut.key(), n)))
	return strings.ToLower(base32.HexEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:20]))
}

// changesFingerprint identifies the requested changes (without the random
// Meet request ID), so a repeated call can tell whether the new series it
// finds already has them.
func changesFingerprint(changes map[string]any) string {
	var m map[string]any
	_ = remarshal(changes, &m)
	if cd, ok := m["conferenceData"].(map[string]any); ok {
		if cr, ok := cd["createRequest"].(map[string]any); ok {
			delete(cr, "requestId")
		}
	}
	b, _ := json.Marshal(m)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// endsBefore reports whether a recurrence has no occurrence from the cut on:
// it has RRULEs and every one has an UNTIL before the cut.
func endsBefore(rules []string, cut cutPoint) bool {
	n := 0
	for _, r := range rules {
		up := strings.ToUpper(strings.TrimSpace(r))
		if !strings.HasPrefix(up, "RRULE:") {
			continue
		}
		n++
		until := ""
		for _, p := range strings.Split(up[len("RRULE:"):], ";") {
			if v, ok := strings.CutPrefix(p, "UNTIL="); ok {
				until = v
			}
		}
		ok := false
		for _, layout := range []string{"20060102T150405Z", "20060102T150405", "20060102"} {
			if t, err := time.Parse(layout, until); err == nil {
				ok = t.Before(cut.limit())
				break
			}
		}
		if !ok {
			return false
		}
	}
	return n > 0
}

// uncertain reports whether a failed write may still have been applied: any
// failure other than a definite refusal from Google (a 4xx other than 408).
func uncertain(err error) bool {
	st := gapi.StatusOf(err)
	return st == 0 || st == 408 || st >= 500
}

func isGone(err error) bool {
	st := gapi.StatusOf(err)
	return st == 404 || st == 410
}

type splitPlan struct {
	cal, instanceID, seriesID string
	cut                       cutPoint
	series                    map[string]any
	recurrence                []string // the series' recurrence as read
	changes                   map[string]any
	fingerprint               string
	sendUpdates               string
}

// splitSeries applies changes to a recurring instance and every later one.
func (s *Service) splitSeries(ctx context.Context, cal, instanceID string, changes map[string]any, sendUpdates, note string) (any, error) {
	if _, ok := changes["start"]; ok {
		if _, ok := changes["end"]; !ok {
			return nil, mcp.UserErr("with this_and_following, give both start_time and end_time when changing the time")
		}
	}
	p := &splitPlan{cal: cal, instanceID: instanceID, changes: changes, sendUpdates: sendUpdates, fingerprint: changesFingerprint(changes)}
	// Splits of one series run one at a time, and each reads the series only
	// once it holds the lock: two cuts computed from the same stale copy could
	// otherwise overlap or bring back occurrences an earlier split removed.
	locked := ""
	if sid, _, ok := parseInstanceID(instanceID); ok {
		unlock, err := lockSeries(ctx, cal, sid)
		if err != nil {
			return nil, err
		}
		defer unlock()
		locked = sid
	}
	live, err := s.findCut(ctx, p)
	if err != nil {
		return nil, err
	}
	if p.seriesID != locked {
		unlock, err := lockSeries(ctx, cal, p.seriesID)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	if err := s.API.Get(ctx, gapi.Calendar, eventPath(cal, p.seriesID), nil, &p.series); err != nil {
		if !live {
			return nil, notFound(err, cal, instanceID)
		}
		return nil, notFound(err, cal, p.seriesID)
	}
	if err := remarshal(p.series["recurrence"], &p.recurrence); err != nil {
		return nil, fmt.Errorf("calendar: unreadable recurrence of series %q: %w", p.seriesID, err)
	}
	// Once the new series may exist, finish (or check) regardless of the
	// caller: a canceled request must not leave the split half done.
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), splitFinishTimeout)
	defer cancel()

	var created *splitEvent
	resumed := false
	if live {
		body, err := s.replacementBody(ctx, p)
		if err != nil {
			return nil, err
		}
		if created, resumed, err = s.createReplacement(ctx, fctx, p, body); err != nil {
			return nil, err
		}
	} else if created, err = s.resumeSplit(ctx, p); err != nil {
		return nil, err
	} else {
		resumed = true
	}
	if resumed && created.marker() != p.fingerprint {
		if created, err = s.applyChanges(ctx, p, created); err != nil {
			return nil, err
		}
	}
	rec, err := s.endOriginal(fctx, p, created.ID)
	if err != nil {
		return nil, err
	}
	res := map[string]any{"updated": true, "this_and_following": true, "calendar_id": cal, "previous_series_id": p.seriesID,
		"previous_series_recurrence": rec, "event": writeView(&created.event)}
	if resumed {
		res["resumed"] = true
		note = strings.TrimSpace(note + " An earlier run of this change had already created the new series; it was reused, not created twice.")
	}
	if note != "" {
		res["note"] = note
	}
	return res, nil
}

// findCut reads the instance and sets the series and cut. live is false when
// the instance is gone or cancelled, as after an earlier run of the same call
// that ended the series before it; its ID then still names series and cut.
func (s *Service) findCut(ctx context.Context, p *splitPlan) (live bool, err error) {
	var inst event
	err = s.API.Get(ctx, gapi.Calendar, eventPath(p.cal, p.instanceID), gapi.Q("fields", "id,status,recurringEventId,originalStartTime"), &inst)
	if err != nil && !isGone(err) {
		return false, err
	}
	if err == nil && inst.RecurringEventID != "" && inst.OriginalStartTime != nil {
		cut, ok := cutFrom(inst.OriginalStartTime)
		if !ok {
			return false, fmt.Errorf("calendar: unreadable original start of %q: %+v", p.instanceID, *inst.OriginalStartTime)
		}
		p.seriesID, p.cut = inst.RecurringEventID, cut
		return inst.Status != "cancelled", nil
	}
	if err == nil && inst.Status != "cancelled" {
		return false, mcp.UserErr("event %q is not an occurrence of a recurring event; this_and_following needs an instance event_id from get_events (with single_events true)", p.instanceID)
	}
	if id, cut, ok := parseInstanceID(p.instanceID); ok {
		p.seriesID, p.cut = id, cut
		return false, nil
	}
	if err != nil {
		return false, notFound(err, p.cal, p.instanceID)
	}
	return false, mcp.UserErr("event %q is cancelled and not an occurrence of a recurring event", p.instanceID)
}

// replacementBody builds and checks the complete new series: a copy of the
// series starting at the cut, with the changes applied.
func (s *Service) replacementBody(ctx context.Context, p *splitPlan) (map[string]any, error) {
	_, newRecurrence := p.changes["recurrence"]
	for _, r := range p.recurrence {
		up := strings.ToUpper(r)
		if strings.HasPrefix(up, "RDATE") {
			return nil, mcp.UserErr("this series has RDATE entries and cannot be split; update the series %q instead", p.seriesID)
		}
		if !newRecurrence && strings.HasPrefix(up, "RRULE:") && strings.Contains(up, "COUNT=") {
			return nil, mcp.UserErr("this series ends after a fixed number of occurrences (COUNT); pass recurrence for the new series too")
		}
	}
	start, end, err := s.replacementTimes(ctx, p)
	if err != nil {
		return nil, err
	}
	body := map[string]any{}
	if err := remarshal(p.series, &body); err != nil {
		return nil, err
	}
	for _, k := range seriesServerFields {
		delete(body, k)
	}
	if cd, ok := body["conferenceData"].(map[string]any); ok {
		delete(cd, "createRequest") // reuse the existing conference, do not create one
	}
	var changes map[string]any
	if err := remarshal(p.changes, &changes); err != nil {
		return nil, err
	}
	for k, v := range changes {
		body[k] = v
	}
	body["start"], body["end"] = start, end
	stripNulls(body)
	ext, _ := body["extendedProperties"].(map[string]any)
	if ext == nil {
		ext = map[string]any{}
		body["extendedProperties"] = ext
	}
	priv, _ := ext["private"].(map[string]any)
	if priv == nil {
		priv = map[string]any{}
		ext["private"] = priv
	}
	priv[splitMarker] = p.fingerprint
	if err := checkReplacement(body); err != nil {
		return nil, err
	}
	return body, nil
}

// replacementTimes gives the new series' start and end: the changed times,
// else the series' own times moved to the cut. Timed boundaries always carry
// a named time zone (the series', else the calendar's): Google requires one
// for recurring events and expands the recurrence in it.
func (s *Service) replacementTimes(ctx context.Context, p *splitPlan) (start, end map[string]any, err error) {
	var sStart, sEnd eventTime
	if err := remarshal(p.series["start"], &sStart); err != nil {
		return nil, nil, err
	}
	if err := remarshal(p.series["end"], &sEnd); err != nil {
		return nil, nil, err
	}
	first, err1 := boundaryTime(sStart)
	last, err2 := boundaryTime(sEnd)
	if err1 != nil || err2 != nil || (sStart.Date != "") != p.cut.allDay() {
		return nil, nil, fmt.Errorf("calendar: unreadable series times %+v %+v (instance at %s)", sStart, sEnd, p.cut)
	}
	if p.cut.limit().Equal(first) {
		return nil, nil, mcp.UserErr("event %q is the first occurrence of its series; update the series %q directly instead", p.instanceID, p.seriesID)
	}
	if p.cut.allDay() {
		start = map[string]any{"date": p.cut.date}
		end = map[string]any{"date": p.cut.limit().Add(last.Sub(first)).Format("2006-01-02")}
	} else {
		start = map[string]any{"dateTime": p.cut.at.Format(time.RFC3339)}
		end = map[string]any{"dateTime": p.cut.at.Add(last.Sub(first)).Format(time.RFC3339)}
	}
	if c, ok := p.changes["start"].(map[string]any); ok {
		start = withoutNulls(c)
	}
	if c, ok := p.changes["end"].(map[string]any); ok {
		end = withoutNulls(c)
	}
	if start, err = s.zoned(ctx, p.cal, start, sStart.TimeZone); err != nil {
		return nil, nil, err
	}
	if end, err = s.zoned(ctx, p.cal, end, firstNonEmpty(sEnd.TimeZone, sStart.TimeZone)); err != nil {
		return nil, nil, err
	}
	return start, end, nil
}

// zoned gives a timed boundary without a zone the named zone (else the
// calendar's) and writes its time in that zone. Dates pass unchanged.
func (s *Service) zoned(ctx context.Context, cal string, b map[string]any, zone string) (map[string]any, error) {
	dt, _ := b["dateTime"].(string)
	if tz, _ := b["timeZone"].(string); dt == "" || tz != "" {
		return b, nil
	}
	t, err := time.Parse(time.RFC3339, dt)
	if err != nil {
		return nil, fmt.Errorf("calendar: unreadable time %q", dt)
	}
	loc, err := loadZone(zone)
	if zone == "" || err != nil {
		if zone, loc, err = s.calendarZone(ctx, cal); err != nil {
			return nil, err
		}
	}
	return map[string]any{"dateTime": t.In(loc).Format(time.RFC3339), "timeZone": zone}, nil
}

// boundaryTime reads an event start/end (a date is midnight UTC).
func boundaryTime(t eventTime) (time.Time, error) {
	if t.Date != "" {
		return time.Parse("2006-01-02", t.Date)
	}
	if v, err := time.Parse(time.RFC3339, t.DateTime); err == nil {
		return v, nil
	}
	loc, err := loadZone(t.TimeZone)
	if err != nil {
		return time.Time{}, err
	}
	return time.ParseInLocation("2006-01-02T15:04:05", t.DateTime, loc)
}

// checkReplacement validates the new series before anything is written.
func checkReplacement(body map[string]any) error {
	var st, en eventTime
	var rec []string
	_ = remarshal(body["start"], &st)
	_ = remarshal(body["end"], &en)
	_ = remarshal(body["recurrence"], &rec)
	if (st.Date == "") == (st.DateTime == "") || (en.Date == "") == (en.DateTime == "") || (st.Date == "") != (en.Date == "") {
		return mcp.UserErr("the new series needs a start and an end that are both dates (all-day) or both times; give both start_time and end_time to change the kind of event")
	}
	a, err1 := boundaryTime(st)
	b, err2 := boundaryTime(en)
	switch {
	case err1 != nil || err2 != nil:
		return mcp.UserErr("the new series has unreadable times (start %v, end %v)", body["start"], body["end"])
	case st.Date != "" && !b.After(a):
		return mcp.UserErr("the new series would end (%s, exclusive) before it starts (%s)", en.Date, st.Date)
	case b.Before(a):
		return mcp.UserErr("the new series would end (%s) before it starts (%s)", en.DateTime, st.DateTime)
	case st.DateTime != "" && len(rec) > 0 && (st.TimeZone == "" || en.TimeZone == ""):
		return mcp.UserErr("a repeating event needs a time zone for its start and end; pass timezone")
	}
	return nil
}

// createReplacement inserts the new series under its derived ID. An ID held
// by a live event means an earlier run of this call created it, and that
// event is used (resumed); an ID held by a deleted event moves on to the next
// derived ID. An uncertain insert is checked by reading the ID back.
func (s *Service) createReplacement(ctx, fctx context.Context, p *splitPlan, body map[string]any) (created *splitEvent, resumed bool, err error) {
	q := gapi.Q("sendUpdates", p.sendUpdates, "conferenceDataVersion", "1", "supportsAttachments", "true", "fields", splitEventFields)
	for n := 0; n < splitIDTries; n++ {
		id := replacementID(p.seriesID, p.cut, n)
		body["id"] = id
		if cd, ok := body["conferenceData"].(map[string]any); ok {
			if cr, ok := cd["createRequest"].(map[string]any); ok {
				cr["requestId"] = id // the same on a repeated call
			}
		}
		var e splitEvent
		err := s.API.Post(ctx, gapi.Calendar, eventsPath(p.cal), q, body, &e)
		if err == nil {
			return &e, false, nil
		}
		conflict := gapi.StatusOf(err) == 409
		if !conflict && !uncertain(err) {
			return nil, false, mcp.UserErr("could not create the new series: %s. Nothing was changed: series %q still has all its occurrences", errText(err), p.seriesID)
		}
		// The ID is taken, or the insert may have gone through: look.
		ex, gerr := s.getEvent(fctx, p.cal, id)
		switch {
		case gerr == nil && ex.Status != "cancelled":
			return ex, conflict, nil
		case gerr == nil || (conflict && isGone(gerr)):
			continue // a deleted event holds this ID
		case isGone(gerr):
			return nil, false, mcp.UserErr("could not create the new series (%s). Nothing was changed: series %q still has all its occurrences. "+
				"If Apps Script may still be running the request, run the same call again: it does not create the series twice", errText(err), p.seriesID)
		case conflict:
			return nil, false, mcp.UserErr("event ID %q for the new series is taken and could not be read (%s). Nothing was changed: series %q still has all its occurrences",
				id, errText(gerr), p.seriesID)
		}
		return nil, false, mcp.UserErr("it is unknown whether the new series %q was created (%s; checking failed: %s). Series %q has not been ended. "+
			"Run the same call again: it finishes the change without creating the series twice", id, errText(err), errText(gerr), p.seriesID)
	}
	return nil, false, mcp.UserErr("could not create the new series: the IDs it uses for series %q at %s are held by deleted events; update the series directly instead",
		p.seriesID, p.cut)
}

// resumeSplit finds the new series created by an earlier run of the same
// call, whose instance no longer belongs to the old series.
func (s *Service) resumeSplit(ctx context.Context, p *splitPlan) (*splitEvent, error) {
	reqs := make([]*gapi.Request, splitIDTries)
	for n := range reqs {
		reqs[n] = &gapi.Request{API: gapi.Calendar, Method: "GET", Path: eventPath(p.cal, replacementID(p.seriesID, p.cut, n)),
			Query: gapi.Q("fields", splitEventFields)}
	}
	resps, err := s.API.Batch(ctx, true, reqs...)
	if err != nil {
		return nil, err
	}
	var firstErr error
	for _, r := range resps {
		if err := r.Err(); err != nil {
			if !isGone(err) && firstErr == nil {
				firstErr = err
			}
			continue
		}
		var e splitEvent
		if err := r.Decode(&e); err == nil && e.ID != "" && e.Status != "cancelled" {
			return &e, nil
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return nil, mcp.UserErr("occurrence %q is no longer part of series %q (it was cancelled, or the series now ends before it), and no new series "+
		"from an earlier this_and_following change was found; use get_events (single_events true) to find a current occurrence", p.instanceID, p.seriesID)
}

// applyChanges patches this call's changes onto a new series that an earlier
// run created with other changes.
func (s *Service) applyChanges(ctx context.Context, p *splitPlan, ex *splitEvent) (*splitEvent, error) {
	var body map[string]any
	if err := remarshal(p.changes, &body); err != nil {
		return nil, err
	}
	_, hasStart := body["start"]
	_, hasEnd := body["end"]
	if hasStart || hasEnd {
		start, end, err := s.replacementTimes(ctx, p)
		if err != nil {
			return nil, err
		}
		if hasStart {
			body["start"] = patchForm(start)
		}
		if hasEnd {
			body["end"] = patchForm(end)
		}
	}
	if cd, ok := body["conferenceData"].(map[string]any); ok {
		if cr, ok := cd["createRequest"].(map[string]any); ok {
			cr["requestId"] = ex.ID + p.fingerprint
		}
	}
	body["extendedProperties"] = map[string]any{"private": map[string]any{splitMarker: p.fingerprint}}
	q := gapi.Q("sendUpdates", p.sendUpdates, "conferenceDataVersion", "1", "supportsAttachments", "true", "fields", splitEventFields)
	var e splitEvent
	if err := s.API.Patch(ctx, gapi.Calendar, eventPath(p.cal, ex.ID), q, body, &e); err != nil {
		state := "has not been ended yet"
		if endsBefore(p.recurrence, p.cut) {
			state = "already ends before it"
		}
		return nil, mcp.UserErr("an earlier run already created the new series %q from %s, but this call's changes could not be applied to it (%s); "+
			"series %q %s. Update event %q directly, or run the same call again", ex.ID, p.cut, errText(err), p.seriesID, state, ex.ID)
	}
	return &e, nil
}

// endOriginal ends the original series just before the cut and returns its
// recurrence. An uncertain failure is checked by reading the series back.
func (s *Service) endOriginal(fctx context.Context, p *splitPlan, newID string) ([]string, error) {
	if endsBefore(p.recurrence, p.cut) {
		return p.recurrence, nil // an earlier run ended it
	}
	truncated := truncateRecurrence(p.recurrence, p.cut.until())
	q := gapi.Q("sendUpdates", p.sendUpdates, "fields", "id")
	err := s.API.Patch(fctx, gapi.Calendar, eventPath(p.cal, p.seriesID), q, map[string]any{"recurrence": truncated}, nil)
	if err == nil {
		return truncated, nil
	}
	if uncertain(err) {
		var cur struct {
			Recurrence []string `json:"recurrence"`
		}
		gerr := s.API.Get(fctx, gapi.Calendar, eventPath(p.cal, p.seriesID), gapi.Q("fields", "recurrence"), &cur)
		if gerr == nil && endsBefore(cur.Recurrence, p.cut) {
			return cur.Recurrence, nil
		}
		if gerr != nil {
			return nil, mcp.UserErr("the new series %q starting %s was created, but it is unknown whether series %q was ended before it (%s; checking failed: %s). "+
				"Run the same call again: it checks and finishes the change without creating anything twice", newID, p.cut, p.seriesID, errText(err), errText(gerr))
		}
	}
	return nil, mcp.UserErr("the new series %q starting %s was created, but series %q could not be ended before it (%s), so both have occurrences from %s on. "+
		"Run the same call again to finish (the new series is not created twice), or delete event %q to undo", newID, p.cut, p.seriesID, errText(err), p.cut, newID)
}

func (s *Service) getEvent(ctx context.Context, cal, id string) (*splitEvent, error) {
	var e splitEvent
	if err := s.API.Get(ctx, gapi.Calendar, eventPath(cal, id), gapi.Q("fields", splitEventFields), &e); err != nil {
		return nil, err
	}
	return &e, nil
}

// patchForm clears the other representation of a start/end for PATCH, which
// merges nested objects (see patchBoundary).
func patchForm(b map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range b {
		out[k] = v
	}
	if _, ok := out["date"]; ok {
		out["dateTime"], out["timeZone"] = nil, nil
	} else {
		out["date"] = nil
	}
	return out
}

func withoutNulls(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		if v != nil {
			out[k] = v
		}
	}
	return out
}

// truncateRecurrence ends every RRULE at until (dropping COUNT/UNTIL).
func truncateRecurrence(rules []string, until string) []string {
	out := make([]string, 0, len(rules))
	for _, r := range rules {
		if strings.HasPrefix(strings.ToUpper(r), "RRULE:") {
			var parts []string
			for _, p := range strings.Split(r[len("RRULE:"):], ";") {
				up := strings.ToUpper(p)
				if p == "" || strings.HasPrefix(up, "COUNT=") || strings.HasPrefix(up, "UNTIL=") {
					continue
				}
				parts = append(parts, p)
			}
			r = "RRULE:" + strings.Join(append(parts, "UNTIL="+until), ";")
		}
		out = append(out, r)
	}
	return out
}

// seriesLocks serializes splits per calendar and series within this server.
var seriesLocks = struct {
	sync.Mutex
	m map[string]chan struct{}
}{m: map[string]chan struct{}{}}

// lockSeries waits (as long as ctx allows) until no other split of the series
// runs, and returns the function that releases it.
func lockSeries(ctx context.Context, cal, seriesID string) (func(), error) {
	key := cal + "\x00" + seriesID
	seriesLocks.Lock()
	ch, ok := seriesLocks.m[key]
	if !ok {
		ch = make(chan struct{}, 1)
		seriesLocks.m[key] = ch
	}
	seriesLocks.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, mcp.UserErr("another change to this recurring series is still running; try again in a moment")
	}
}

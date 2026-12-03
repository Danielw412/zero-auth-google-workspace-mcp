package sheets

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
)

// Smart chips (Drive file/folder links and people) written with updateCells
// chipRuns, ported from the Python server's modify_sheet_values(chips=...).

const (
	// maxChipsPerUpdate: Sheets rejected more than about 10 Drive chips in one
	// batchUpdate in the Python server's testing; stay below it.
	maxChipsPerUpdate = 8
	maxChipCells      = 400
)

var driveIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{20,}$`)

// chipProps parses one chip: a Drive URL/ID, an email, or an object with
// type/uri/url/email/file_id/folder_id/id.
func chipProps(item any, defType string) (map[string]any, error) {
	kind := strings.ToLower(defType)
	var uri, email string
	switch v := item.(type) {
	case map[string]any:
		if t, ok := v["type"].(string); ok {
			kind = strings.ToLower(t)
		}
		uri, _ = v["uri"].(string)
		if uri == "" {
			uri, _ = v["url"].(string)
		}
		email, _ = v["email"].(string)
		if uri == "" && email == "" {
			switch {
			case str(v["folder_id"]) != "":
				uri, kind = "https://drive.google.com/drive/folders/"+str(v["folder_id"]), "drive"
			case str(v["file_id"]) != "":
				uri, kind = "https://drive.google.com/file/d/"+str(v["file_id"])+"/view", "drive"
			case str(v["id"]) != "":
				uri, kind = "https://drive.google.com/open?id="+str(v["id"]), "drive"
			}
		}
	case string:
		val := strings.TrimSpace(v)
		switch kind {
		case "":
			switch {
			case strings.HasPrefix(val, "http://") || strings.HasPrefix(val, "https://") || strings.Contains(val, "drive.google.com"):
				kind, uri = "drive", val
			case strings.Contains(val, "@"):
				kind, email = "person", strings.TrimSpace(strings.TrimPrefix(val, "mailto:"))
			case driveIDRe.MatchString(val):
				kind, uri = "drive", "https://drive.google.com/open?id="+val
			default:
				return nil, mcp.UserErr("cannot tell what chip %q is: pass a Drive URL or file ID, an email address, or set chip_type", val)
			}
		case "drive":
			uri = val
			if !strings.HasPrefix(val, "http://") && !strings.HasPrefix(val, "https://") {
				uri = "https://drive.google.com/open?id=" + val
			}
		case "person":
			email = strings.TrimSpace(strings.TrimPrefix(val, "mailto:"))
		}
	default:
		return nil, mcp.UserErr("chips must contain strings or objects, not %v", item)
	}
	switch kind {
	case "drive":
		if uri == "" {
			return nil, mcp.UserErr("a Drive chip needs a URL or file/folder ID (got %v)", item)
		}
		return map[string]any{"richLinkProperties": map[string]any{"uri": uri}}, nil
	case "person":
		if email == "" {
			return nil, mcp.UserErr("a person chip needs an email address (got %v)", item)
		}
		return map[string]any{"personProperties": map[string]any{"email": email}}, nil
	}
	return nil, mcp.UserErr("unknown chip type %q: use drive or person", kind)
}

// richLinkType classifies a rich link chip read from a cell by its URI. Only
// Drive chips can be written, but cells may also hold YouTube, Calendar event
// and Maps chips; anything else is a generic rich_link.
func richLinkType(uri string) string {
	u, err := url.Parse(strings.TrimSpace(uri))
	if err != nil || u.Host == "" {
		return "rich_link"
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	switch {
	case host == "drive.google.com" || host == "docs.google.com":
		return "drive"
	case host == "youtube.com" || strings.HasSuffix(host, ".youtube.com") || host == "youtu.be":
		return "youtube"
	case host == "calendar.google.com":
		return "calendar_event"
	case host == "maps.google.com" || host == "maps.app.goo.gl" ||
		(host == "google.com" || host == "goo.gl") && strings.HasPrefix(u.Path, "/maps"):
		return "maps"
	}
	return "rich_link"
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return x.String()
	}
	return ""
}

func emptyChip(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	}
	return false
}

// chipCell builds the CellData for one cell: a single chip or a list of
// chips in the same cell. nil for an empty item.
func chipCell(item any, defType string) (map[string]any, int, error) {
	if emptyChip(item) {
		return nil, 0, nil
	}
	items, many := item.([]any)
	if !many {
		items = []any{item}
	}
	var runs []any
	for _, it := range items {
		if emptyChip(it) {
			continue
		}
		p, err := chipProps(it, defType)
		if err != nil {
			return nil, 0, err
		}
		runs = append(runs, map[string]any{"startIndex": len(runs) * 2, "chip": p})
	}
	if len(runs) == 0 {
		return nil, 0, nil
	}
	text := strings.TrimSpace(strings.Repeat("@ ", len(runs)))
	return map[string]any{"userEnteredValue": map[string]any{"stringValue": text}, "chipRuns": runs}, len(runs), nil
}

type chipUpdate struct {
	row, col, chips int
	data            map[string]any
}

// placeChips maps the chips argument onto cells of the target bounds
// (zero-based, inclusive, -1 = open), like the Python server: one cell gets
// everything; a row or column range takes a list one item per cell; a grid
// takes a 2D list (or a flat list in row-major order); a single item fills
// every cell of a bounded range.
func placeChips(chips any, sc, sr, ec, er int, defType string) ([]chipUpdate, error) {
	r0, c0 := max(sr, 0), max(sc, 0)
	singleRow := sr >= 0 && er >= 0 && sr == er
	singleCol := sc >= 0 && ec >= 0 && sc == ec
	var out []chipUpdate
	add := func(row, col int, item any) error {
		d, n, err := chipCell(item, defType)
		if err != nil || d == nil {
			return err
		}
		if len(out) >= maxChipCells {
			return mcp.UserErr("at most %d cells of chips per call", maxChipCells)
		}
		out = append(out, chipUpdate{row: row, col: col, chips: n, data: d})
		return nil
	}
	list, isList := chips.([]any)
	if singleRow && singleCol {
		if isList && len(list) == 1 {
			if inner, ok := list[0].([]any); ok {
				chips = inner
			}
		}
		return out, add(r0, c0, chips)
	}
	numCols, numRows := -1, -1
	if ec >= 0 {
		numCols = ec - c0 + 1
	}
	if er >= 0 {
		numRows = er - r0 + 1
	}
	grid2D := (numCols < 0 || numCols > 1) && (numRows < 0 || numRows > 1)
	if grid2D && isList && len(list) > 0 {
		if _, ok := list[0].([]any); ok {
			if numRows > 0 && len(list) > numRows {
				return nil, mcp.UserErr("chips has %d rows but the range has %d", len(list), numRows)
			}
			for i, rowItem := range list {
				row, ok := rowItem.([]any)
				if !ok {
					row = []any{rowItem}
				}
				if numCols > 0 && len(row) > numCols {
					return nil, mcp.UserErr("chips row %d has %d cells but the range has %d columns", i, len(row), numCols)
				}
				for j, it := range row {
					if err := add(r0+i, c0+j, it); err != nil {
						return nil, err
					}
				}
			}
			return out, nil
		}
	}
	if isList {
		switch {
		case singleRow:
			if numCols > 0 && len(list) > numCols {
				return nil, mcp.UserErr("%d chips do not fit in the range's %d cells", len(list), numCols)
			}
			for j, it := range list {
				if err := add(r0, c0+j, it); err != nil {
					return nil, err
				}
			}
		case singleCol || (er < 0 && ec < 0):
			if numRows > 0 && len(list) > numRows {
				return nil, mcp.UserErr("%d chips do not fit in the range's %d cells", len(list), numRows)
			}
			for i, it := range list {
				if err := add(r0+i, c0, it); err != nil {
					return nil, err
				}
			}
		default:
			cols, rows := max(numCols, 1), max(numRows, 1)
			if er >= 0 && len(list) > cols*rows {
				return nil, mcp.UserErr("%d chips do not fit in the range's %d cells", len(list), cols*rows)
			}
			for i, it := range list {
				if err := add(r0+i/cols, c0+i%cols, it); err != nil {
					return nil, err
				}
			}
		}
		return out, nil
	}
	if er >= 0 && ec >= 0 {
		for r := r0; r <= er; r++ {
			for c := c0; c <= ec; c++ {
				if err := add(r, c, chips); err != nil {
					return nil, err
				}
			}
		}
		return out, nil
	}
	return out, add(r0, c0, chips)
}

// decodeChips accepts JSON chips or a string: a JSON-encoded value, or one
// plain URL/ID/email.
func decodeChips(raw json.RawMessage) (any, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, mcp.UserErr("invalid chips: %v", err)
	}
	if s, ok := v.(string); ok {
		t := strings.TrimSpace(s)
		if strings.HasPrefix(t, "[") || strings.HasPrefix(t, "{") || strings.HasPrefix(t, `"`) {
			var inner any
			d := json.NewDecoder(strings.NewReader(t))
			d.UseNumber()
			if d.Decode(&inner) == nil {
				return inner, nil
			}
		}
	}
	return v, nil
}

func (s *Service) writeChips(ctx context.Context, id string, a modifyArgs) (any, error) {
	if a.ChipType != "" && a.ChipType != "drive" && a.ChipType != "person" {
		return nil, mcp.UserErr("chip_type must be drive or person")
	}
	chips, err := decodeChips(a.Chips)
	if err != nil {
		return nil, err
	}
	ss, err := s.get(ctx, id, resolveFields)
	if err != nil {
		return nil, err
	}
	g, _, err := ss.resolve("range_name", a.RangeName)
	if err != nil {
		return nil, err
	}
	sc, sr, ec, er := g.bounds()
	cells, err := placeChips(chips, sc, sr, ec, er, a.ChipType)
	if err != nil {
		return nil, err
	}
	if len(cells) == 0 {
		return nil, mcp.UserErr("chips holds no chips")
	}
	// Group the cells into batchUpdates of at most maxChipsPerUpdate chips.
	var groups [][]chipUpdate
	var cur []chipUpdate
	n, total := 0, 0
	for _, c := range cells {
		if c.chips > maxChipsPerUpdate {
			return nil, mcp.UserErr("one cell can hold at most %d chips", maxChipsPerUpdate)
		}
		if len(cur) > 0 && n+c.chips > maxChipsPerUpdate {
			groups, cur, n = append(groups, cur), nil, 0
		}
		cur, n, total = append(cur, c), n+c.chips, total+c.chips
	}
	groups = append(groups, cur)
	var reqs []*gapi.Request
	for _, grp := range groups {
		var updates []any
		for _, c := range grp {
			updates = append(updates, map[string]any{"updateCells": map[string]any{
				"range":  gridRange{SheetID: g.SheetID, StartRowIndex: intp(c.row), EndRowIndex: intp(c.row + 1), StartColumnIndex: intp(c.col), EndColumnIndex: intp(c.col + 1)},
				"rows":   []any{map[string]any{"values": []any{c.data}}},
				"fields": "userEnteredValue,chipRuns",
			}})
		}
		reqs = append(reqs, &gapi.Request{API: gapi.Sheets, Method: "POST", Path: spreadsheetPath(id) + ":batchUpdate", Body: map[string]any{"requests": updates}})
	}
	written := 0
	var firstErr error
	for i := 0; i < len(reqs); i += gapi.MaxBatch {
		chunk := reqs[i:min(len(reqs), i+gapi.MaxBatch)]
		var resps []*gapi.Response
		if len(chunk) == 1 {
			r, err := s.API.Do(ctx, chunk[0])
			if r == nil && err != nil {
				return nil, chipErr(written, len(cells), err)
			}
			resps = []*gapi.Response{r}
		} else if resps, err = s.API.Batch(ctx, false, chunk...); err != nil {
			return nil, chipErr(written, len(cells), err)
		}
		for j, r := range resps {
			if err := r.Err(); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			written += len(groups[i+j])
		}
	}
	if firstErr != nil {
		return nil, chipErr(written, len(cells), firstErr)
	}
	return map[string]any{"inserted": true, "spreadsheet_id": id, "range": g.a1(ss.titles()), "chips": total, "cells": len(cells)}, nil
}

func chipErr(written, cells int, err error) error {
	if written == 0 {
		return err
	}
	return mcp.UserErr("%s", fmt.Sprintf("wrote smart chips to %d of %d cells, then Google Sheets rejected the rest: %s", written, cells, userText(err)))
}

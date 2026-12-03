package sheets

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

// ---------------------------------------------------------------------------
// create_sheet

type createSheetArgs struct {
	SpreadsheetID            string `json:"spreadsheet_id"`
	SheetName                string `json:"sheet_name"`
	SourceSheetName          string `json:"source_sheet_name"`
	InsertSheetIndex         *int   `json:"insert_sheet_index"`
	DestinationSpreadsheetID string `json:"destination_spreadsheet_id"`
	RowCount                 int    `json:"row_count"`
	ColumnCount              int    `json:"column_count"`
}

func (s *Service) createSheet(ctx context.Context, a createSheetArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	if a.InsertSheetIndex != nil && *a.InsertSheetIndex < 0 {
		return nil, mcp.UserErr("insert_sheet_index must not be negative")
	}
	source := strings.TrimSpace(a.SourceSheetName)
	dest := ""
	if strings.TrimSpace(a.DestinationSpreadsheetID) != "" {
		if dest, err = checkSpreadsheetID("destination_spreadsheet_id", a.DestinationSpreadsheetID); err != nil {
			return nil, err
		}
		if source == "" {
			return nil, mcp.UserErr("destination_spreadsheet_id needs source_sheet_name (the tab to copy)")
		}
	}
	name := strings.TrimSpace(a.SheetName)
	if source == "" {
		if a.RowCount < 0 || a.ColumnCount < 0 {
			return nil, mcp.UserErr("row_count and column_count must be positive")
		}
		props := map[string]any{}
		if name != "" {
			props["title"] = name
		}
		if a.InsertSheetIndex != nil {
			props["index"] = *a.InsertSheetIndex
		}
		if a.RowCount > 0 || a.ColumnCount > 0 {
			gp := map[string]any{}
			if a.RowCount > 0 {
				gp["rowCount"] = a.RowCount
			}
			if a.ColumnCount > 0 {
				gp["columnCount"] = a.ColumnCount
			}
			props["gridProperties"] = gp
		}
		replies, err := s.batchUpdate(ctx, id, []any{map[string]any{"addSheet": map[string]any{"properties": props}}})
		if err != nil {
			return nil, err
		}
		var added struct {
			Properties sheetProps `json:"properties"`
		}
		if err := reply(replies, 0, "addSheet", &added); err != nil {
			return nil, err
		}
		p := added.Properties
		return map[string]any{"created": true, "spreadsheet_id": id, "sheet_id": p.SheetID, "title": p.Title, "index": p.Index}, nil
	}
	if a.RowCount > 0 || a.ColumnCount > 0 {
		return nil, mcp.UserErr("row_count and column_count are only for a new empty tab, not a copy")
	}
	ss, err := s.get(ctx, id, propsFields)
	if err != nil {
		return nil, err
	}
	src, err := ss.findSheet(source)
	if err != nil {
		return nil, err
	}
	srcID := src.Properties.SheetID
	if dest == "" || dest == id {
		dup := map[string]any{"sourceSheetId": srcID}
		if name != "" {
			dup["newSheetName"] = name
		}
		if a.InsertSheetIndex != nil {
			dup["insertSheetIndex"] = *a.InsertSheetIndex
		}
		replies, err := s.batchUpdate(ctx, id, []any{map[string]any{"duplicateSheet": dup}})
		if err != nil {
			return nil, err
		}
		var d struct {
			Properties sheetProps `json:"properties"`
		}
		if err := reply(replies, 0, "duplicateSheet", &d); err != nil {
			return nil, err
		}
		p := d.Properties
		return map[string]any{"duplicated": true, "spreadsheet_id": id, "source_sheet": src.Properties.Title, "sheet_id": p.SheetID, "title": p.Title, "index": p.Index}, nil
	}
	var p sheetProps
	copyPath := gapi.Path("/spreadsheets/%s/sheets/%s", id, strconv.Itoa(srcID)) + ":copyTo"
	if err := s.API.Post(ctx, gapi.Sheets, copyPath, nil, map[string]any{"destinationSpreadsheetId": dest}, &p); err != nil {
		return nil, err
	}
	out := map[string]any{"copied": true, "spreadsheet_id": dest, "source_spreadsheet_id": id, "source_sheet": src.Properties.Title,
		"sheet_id": p.SheetID, "title": p.Title, "index": p.Index}
	upd := map[string]any{"sheetId": p.SheetID}
	var fields []string
	if name != "" {
		upd["title"] = name
		fields = append(fields, "title")
	}
	if a.InsertSheetIndex != nil {
		upd["index"] = *a.InsertSheetIndex
		fields = append(fields, "index")
	}
	if len(fields) > 0 {
		req := map[string]any{"updateSheetProperties": map[string]any{"properties": upd, "fields": strings.Join(fields, ",")}}
		if _, err := s.batchUpdate(ctx, dest, []any{req}); err != nil {
			out["warning"] = fmt.Sprintf("the tab was copied as %q but could not be renamed or moved: %s", p.Title, userText(err))
			return out, nil
		}
		if name != "" {
			out["title"] = name
		}
		if a.InsertSheetIndex != nil {
			out["index"] = *a.InsertSheetIndex
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// manage_sheet_tab

type tabArgs struct {
	SpreadsheetID string  `json:"spreadsheet_id"`
	SheetName     string  `json:"sheet_name"`
	Action        string  `json:"action"`
	NewName       string  `json:"new_name"`
	NewIndex      *int    `json:"new_index"`
	TabColor      *string `json:"tab_color"`
	ShowGridlines *bool   `json:"show_gridlines"`
}

func (s *Service) manageSheetTab(ctx context.Context, a tabArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if err := ws.OneOf("action", action, "rename", "delete", "hide", "unhide", "reorder", "style", "duplicate"); err != nil {
		return nil, err
	}
	if err := ws.Need("sheet_name", a.SheetName); err != nil {
		return nil, err
	}
	newName := strings.TrimSpace(a.NewName)
	switch {
	case action == "rename" && newName == "":
		return nil, mcp.UserErr("new_name is required to rename")
	case action == "reorder" && a.NewIndex == nil:
		return nil, mcp.UserErr("new_index is required to reorder")
	case a.NewIndex != nil && *a.NewIndex < 0:
		return nil, mcp.UserErr("new_index must not be negative")
	case newName != "" && action != "rename" && action != "duplicate":
		return nil, mcp.UserErr("new_name only applies to rename and duplicate")
	case a.NewIndex != nil && action != "reorder" && action != "duplicate":
		return nil, mcp.UserErr("new_index only applies to reorder and duplicate")
	case (a.TabColor != nil || a.ShowGridlines != nil) && action != "style":
		return nil, mcp.UserErr("tab_color and show_gridlines only apply to action=style")
	case action == "style" && a.TabColor == nil && a.ShowGridlines == nil:
		return nil, mcp.UserErr("style needs tab_color and/or show_gridlines")
	}
	props := map[string]any{}
	var fields []string
	var summary []string
	if action == "style" {
		if a.TabColor != nil {
			c := strings.TrimSpace(*a.TabColor)
			if strings.EqualFold(c, "none") || c == "" {
				props["tabColorStyle"] = map[string]any{}
				summary = append(summary, "tab color removed")
			} else {
				rgb, err := parseHexColor("tab_color", c)
				if err != nil {
					return nil, err
				}
				props["tabColorStyle"] = map[string]any{"rgbColor": rgb}
				summary = append(summary, "tab color "+c)
			}
			fields = append(fields, "tabColorStyle")
		}
		if a.ShowGridlines != nil {
			props["gridProperties"] = map[string]any{"hideGridlines": !*a.ShowGridlines}
			fields = append(fields, "gridProperties.hideGridlines")
			summary = append(summary, map[bool]string{true: "gridlines shown", false: "gridlines hidden"}[*a.ShowGridlines])
		}
	}

	ss, err := s.get(ctx, id, propsFields)
	if err != nil {
		return nil, err
	}
	sh, err := ss.findSheet(a.SheetName)
	if err != nil {
		return nil, err
	}
	p := sh.Properties
	props["sheetId"] = p.SheetID
	out := map[string]any{"spreadsheet_id": id, "sheet_id": p.SheetID, "sheet": p.Title, "action": action}
	var req map[string]any
	switch action {
	case "delete":
		if len(ss.Sheets) == 1 {
			return nil, mcp.UserErr("cannot delete %q: a spreadsheet must keep at least one tab", p.Title)
		}
		req = map[string]any{"deleteSheet": map[string]any{"sheetId": p.SheetID}}
	case "rename":
		props["title"], fields = newName, []string{"title"}
		out["new_name"] = newName
	case "hide", "unhide":
		if action == "hide" && !p.Hidden {
			visible := 0
			for _, t := range ss.Sheets {
				if !t.Properties.Hidden {
					visible++
				}
			}
			if visible <= 1 {
				return nil, mcp.UserErr("cannot hide %q: it is the only visible tab", p.Title)
			}
		}
		props["hidden"], fields = action == "hide", []string{"hidden"}
	case "reorder":
		n := *a.NewIndex
		if n >= len(ss.Sheets) {
			return nil, mcp.UserErr("new_index must be less than the number of tabs (%d)", len(ss.Sheets))
		}
		// Sheets reads the index before taking the tab out of its old place.
		idx := n
		if n > p.Index {
			idx = n + 1
		}
		props["index"], fields = idx, []string{"index"}
		out["new_index"] = n
	case "style":
		if a.ShowGridlines != nil && p.SheetType != "" && p.SheetType != "GRID" {
			return nil, mcp.UserErr("%q is a %s sheet and has no gridlines", p.Title, p.SheetType)
		}
		out["applied"] = summary
	case "duplicate":
		dup := map[string]any{"sourceSheetId": p.SheetID}
		if newName != "" {
			dup["newSheetName"] = newName
		}
		if a.NewIndex != nil {
			dup["insertSheetIndex"] = *a.NewIndex
		}
		req = map[string]any{"duplicateSheet": dup}
	}
	if req == nil {
		req = map[string]any{"updateSheetProperties": map[string]any{"properties": props, "fields": strings.Join(fields, ",")}}
	}
	replies, err := s.batchUpdate(ctx, id, []any{req})
	if err != nil {
		return nil, err
	}
	if action == "duplicate" {
		var d struct {
			Properties sheetProps `json:"properties"`
		}
		if err := reply(replies, 0, "duplicateSheet", &d); err != nil {
			return nil, err
		}
		out["new_sheet_id"], out["new_name"], out["new_index"] = d.Properties.SheetID, d.Properties.Title, d.Properties.Index
	}
	out["ok"] = true
	return out, nil
}

// ---------------------------------------------------------------------------
// list_sheet_tables / append_table_rows

func (s *Service) listSheetTables(ctx context.Context, a idArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	ss, err := s.get(ctx, id, "sheets(properties(sheetId,title),tables(tableId,name,range,columnProperties(columnIndex,columnName,columnType)))")
	if err != nil {
		return nil, err
	}
	titles := ss.titles()
	tables := []map[string]any{}
	for _, sh := range ss.Sheets {
		for _, t := range sh.Tables {
			var cols []map[string]any
			for _, c := range t.ColumnProperties {
				col := map[string]any{"name": c.ColumnName}
				if c.ColumnType != "" {
					col["type"] = c.ColumnType
				}
				cols = append(cols, col)
			}
			tables = append(tables, map[string]any{"table_id": t.TableID, "name": t.Name, "sheet": sh.Properties.Title,
				"sheet_id": sh.Properties.SheetID, "range": t.Range.a1(titles), "columns": cols})
		}
	}
	return map[string]any{"spreadsheet_id": id, "tables": tables, "count": len(tables)}, nil
}

type appendTableArgs struct {
	SpreadsheetID string     `json:"spreadsheet_id"`
	TableID       string     `json:"table_id"`
	Values        ws.JSONArg `json:"values"`
}

// extendedValue maps a cell to a Sheets ExtendedValue.
func extendedValue(v any) map[string]any {
	switch x := v.(type) {
	case nil:
		return nil
	case bool:
		return map[string]any{"boolValue": x}
	case json.Number:
		return map[string]any{"numberValue": x}
	case string:
		if strings.HasPrefix(x, "=") {
			return map[string]any{"formulaValue": x}
		}
		return map[string]any{"stringValue": x}
	}
	return map[string]any{"stringValue": fmt.Sprint(v)}
}

func (s *Service) appendTableRows(ctx context.Context, a appendTableArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	if err := ws.Need("table_id", a.TableID); err != nil {
		return nil, err
	}
	if a.Values.Empty() {
		return nil, mcp.UserErr("values is required (rows to append)")
	}
	rows, err := parseRows("values", a.Values)
	if err != nil {
		return nil, err
	}
	ss, err := s.get(ctx, id, "sheets(properties(sheetId,title),tables(tableId,name))")
	if err != nil {
		return nil, err
	}
	var found *table
	var sh *sheet
	want := strings.TrimSpace(a.TableID)
	for i := range ss.Sheets {
		for j := range ss.Sheets[i].Tables {
			t := &ss.Sheets[i].Tables[j]
			if t.TableID == want || (found == nil && strings.EqualFold(t.Name, want)) {
				found, sh = t, &ss.Sheets[i]
			}
		}
	}
	if found == nil {
		return nil, mcp.UserErr("table %q not found in the spreadsheet; use list_sheet_tables for the table IDs", want)
	}
	var rowData []any
	for _, row := range rows {
		cells := make([]any, 0, len(row))
		for _, c := range row {
			cell := map[string]any{}
			if ev := extendedValue(c); ev != nil {
				cell["userEnteredValue"] = ev
			}
			cells = append(cells, cell)
		}
		rowData = append(rowData, map[string]any{"values": cells})
	}
	req := map[string]any{"appendCells": map[string]any{"sheetId": sh.Properties.SheetID, "tableId": found.TableID, "rows": rowData, "fields": "userEnteredValue"}}
	if _, err := s.batchUpdate(ctx, id, []any{req}); err != nil {
		return nil, err
	}
	return map[string]any{"appended": true, "spreadsheet_id": id, "table_id": found.TableID, "table": found.Name, "sheet": sh.Properties.Title, "rows": len(rows)}, nil
}

// ---------------------------------------------------------------------------
// resize_sheet_dimensions

// intList accepts [1, "2"], "1,2" or "[1,2]".
type intList []int

func (l *intList) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "[") {
			b = []byte(s)
		} else {
			*l = nil
			for _, part := range strings.Split(s, ",") {
				if part = strings.TrimSpace(part); part == "" {
					continue
				}
				n, err := strconv.Atoi(part)
				if err != nil {
					return mcp.UserErr("expected row numbers, got %q", part)
				}
				*l = append(*l, n)
			}
			return nil
		}
	}
	var raw []any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return mcp.UserErr("expected a list of row numbers")
	}
	*l = nil
	for _, v := range raw {
		n, ok := toInt(v)
		if !ok {
			return mcp.UserErr("expected row numbers, got %v", v)
		}
		*l = append(*l, n)
	}
	return nil
}

// strList accepts ["A","B"], "A,B" or "[\"A\",\"B\"]".
type strList []string

func (l *strList) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "[") {
			b = []byte(s)
		} else {
			*l = nil
			for _, part := range strings.Split(s, ",") {
				if part = strings.TrimSpace(part); part != "" {
					*l = append(*l, part)
				}
			}
			return nil
		}
	}
	var raw []any
	if err := json.Unmarshal(b, &raw); err != nil {
		return mcp.UserErr("expected a list of column letters")
	}
	*l = nil
	for _, v := range raw {
		*l = append(*l, strings.TrimSpace(fmt.Sprint(v)))
	}
	return nil
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := strconv.Atoi(x.String())
		return n, err == nil
	case float64:
		return int(x), x == float64(int(x))
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		return n, err == nil
	}
	return 0, false
}

type resizeArgs struct {
	SpreadsheetID     string     `json:"spreadsheet_id"`
	SheetName         string     `json:"sheet_name"`
	ColumnSizes       ws.JSONArg `json:"column_sizes"`
	RowSizes          ws.JSONArg `json:"row_sizes"`
	AutoResizeColumns strList    `json:"auto_resize_columns"`
	AutoResizeRows    intList    `json:"auto_resize_rows"`
	FrozenRowCount    *int       `json:"frozen_row_count"`
	FrozenColumnCount *int       `json:"frozen_column_count"`
	HideColumns       strList    `json:"hide_columns"`
	UnhideColumns     strList    `json:"unhide_columns"`
	HideRows          intList    `json:"hide_rows"`
	UnhideRows        intList    `json:"unhide_rows"`
	InsertRows        *int       `json:"insert_rows"`
	InsertRowsAt      *int       `json:"insert_rows_at"`
	InsertColumns     *int       `json:"insert_columns"`
	InsertColumnsAt   string     `json:"insert_columns_at"`
	DeleteRows        intList    `json:"delete_rows"`
	DeleteRowRange    string     `json:"delete_row_range"`
	DeleteColumns     strList    `json:"delete_columns"`
}

// span is a zero-based half-open [start, end) run of rows or columns.
type span struct{ start, end int }

// columnIndexes parses column letters ("C") and letter ranges ("C:E").
func columnIndexes(name string, list []string) ([]int, error) {
	var out []int
	for _, item := range list {
		a, b, isRange := strings.Cut(strings.ToUpper(strings.TrimSpace(item)), ":")
		ca, ok1 := colIndex(a)
		cb := ca
		ok2 := true
		if isRange {
			cb, ok2 = colIndex(b)
		}
		if !ok1 || !ok2 {
			return nil, mcp.UserErr("%s: %q is not a column letter (like C) or letter range (like C:E)", name, item)
		}
		if cb < ca {
			ca, cb = cb, ca
		}
		for c := ca; c <= cb; c++ {
			out = append(out, c)
		}
	}
	return out, nil
}

func rowIndexes(name string, rows []int) ([]int, error) {
	out := make([]int, 0, len(rows))
	for _, r := range rows {
		if r < 1 {
			return nil, mcp.UserErr("%s: row numbers start at 1 (got %d)", name, r)
		}
		out = append(out, r-1)
	}
	return out, nil
}

// spans groups indexes into contiguous runs; descending order when desc
// (so deleting them one after another keeps earlier indexes valid).
func spans(idx []int, desc bool) []span {
	if len(idx) == 0 {
		return nil
	}
	s := append([]int(nil), idx...)
	sort.Ints(s)
	var out []span
	for _, v := range s {
		if n := len(out); n > 0 && v <= out[n-1].end {
			out[n-1].end = max(out[n-1].end, v+1)
			continue
		}
		out = append(out, span{v, v + 1})
	}
	if desc {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out
}

func deletedBefore(ss []span, index int) int {
	n := 0
	for _, s := range ss {
		n += max(0, min(index, s.end)-s.start)
	}
	return n
}

func dimRange(sheetID int, dim string, sp span) map[string]any {
	return map[string]any{"sheetId": sheetID, "dimension": dim, "startIndex": sp.start, "endIndex": sp.end}
}

// spanLen is the number of indexes in sps.
func spanLen(sps []span) int {
	n := 0
	for _, s := range sps {
		n += s.end - s.start
	}
	return n
}

// shiftSpans maps descending spans of original indexes to the indexes they
// have after n were inserted before index at, splitting a span the insert
// falls inside (the new rows between its halves stay).
func shiftSpans(sps []span, at, n int) []span {
	var out []span
	for _, s := range sps {
		switch {
		case s.start >= at:
			out = append(out, span{s.start + n, s.end + n})
		case s.end <= at:
			out = append(out, s)
		default:
			out = append(out, span{at + n, s.end + n}, span{s.start, at})
		}
	}
	return out
}

// dimPlan orders the freeze, deletes and insert of one dimension (rows or
// columns) of resize_sheet_dimensions. Sheets refuses every request that
// leaves no unfrozen row (column): freezing them all, or deleting the last
// unfrozen ones ("it is not possible to delete all non-frozen rows"). Deleting
// frozen rows shrinks the frozen area with them, so they do not count.
type dimPlan struct {
	dim, what, arg, key string // "ROWS", "rows", "frozen_row_count", "frozenRowCount"
	size, frozen        int    // the grid now; size 0 = unknown (not a grid tab)
	del                 []span // original indexes, descending
	insN, insAt         int    // insert insN before original index insAt (-1 = append); insN 0 = none
	label               string // where the insert goes, for the change list
	want                *int   // requested frozen count

	// The plan: freeze to early before the deletes and to late after the
	// insert; insertFirst sends the insert before the deletes.
	early, late *int
	insertFirst bool
}

func (p *dimPlan) plan(sheet string) error {
	if p.size <= 0 {
		// Size unknown: shrinking freezes before the deletes, growing ones after the insert.
		if p.want != nil && *p.want <= p.frozen {
			p.early = p.want
		} else {
			p.late = p.want
		}
		return nil
	}
	if len(p.del) > 0 && p.del[0].end > p.size {
		last := span{p.size - 1, p.size}
		past := span{p.del[0].end - 1, p.del[0].end}
		return mcp.UserErr("cannot delete %s %s: %q has %d %s (the last is %s)", strings.TrimSuffix(p.what, "s"),
			describeSpans([]span{past}, p.dim), sheet, p.size, p.what, describeSpans([]span{last}, p.dim))
	}
	deleted := spanLen(p.del)
	final := p.size - deleted + p.insN
	if p.want != nil && *p.want > 0 && *p.want >= final {
		return mcp.UserErr("%s %d would freeze all %d %s %q has after this call; leave at least one unfrozen", p.arg, *p.want, final, p.what, sheet)
	}
	// Candidate orders, in order of preference: as asked (a shrinking freeze
	// first, a growing one last; deletes before the insert), the insert first
	// when it adds unfrozen rows, then with the freeze lifted during the
	// deletes and set to the requested count at the end.
	type order struct {
		early       *int
		insertFirst bool
	}
	var asked *int
	if p.want != nil && *p.want <= p.frozen {
		asked = p.want
	}
	orders := []order{{asked, false}, {asked, true}}
	if p.want != nil {
		zero := 0
		orders = append(orders, order{&zero, false}, order{&zero, true})
	}
	for _, o := range orders {
		f := p.frozen
		if o.early != nil {
			f = *o.early
		}
		// Deleting frozen rows shrinks the frozen area: only deleted
		// unfrozen rows reduce the unfrozen ones.
		unfrozen := p.size - f - (deleted - deletedBefore(p.del, f))
		if o.insertFirst {
			// Only an insert below the frozen rows surely adds unfrozen ones
			// (one at the frozen boundary may join the frozen area).
			if p.insN == 0 || f > 0 && p.insAt >= 0 && p.insAt <= f {
				continue
			}
			unfrozen += p.insN
		}
		if unfrozen < 1 {
			continue
		}
		p.early, p.insertFirst = o.early, o.insertFirst
		if p.want != nil && (o.early == nil || *o.early != *p.want || p.touchesFrozen(f)) {
			p.late = p.want
		}
		return nil
	}
	one := strings.TrimSuffix(p.what, "s")
	if p.frozen == 0 || deleted >= p.size {
		return mcp.UserErr("cannot delete every %s of %q: a sheet keeps at least one %s; delete fewer or add some with insert_%s in the same call",
			one, sheet, one, p.what)
	}
	return mcp.UserErr("deleting %s %s would leave %q with only its %d frozen %s, and Sheets keeps at least one unfrozen %s: delete fewer, "+
		"insert %s below the frozen ones in the same call (insert_%s), or lower %s", p.what, describeSpans(spans(spanIdx(p.del), false), p.dim),
		sheet, p.frozen, p.what, one, p.what, p.what, p.arg)
}

// touchesFrozen reports whether the chosen deletes or insert reach into the
// f frozen rows (or the boundary below them), which changes the frozen count:
// a requested count is then set again at the end.
func (p *dimPlan) touchesFrozen(f int) bool {
	if f == 0 {
		return false
	}
	if deletedBefore(p.del, f) > 0 {
		return true
	}
	if p.insN == 0 || p.insAt < 0 {
		return false
	}
	if p.insertFirst {
		return p.insAt <= f
	}
	return p.insAt-deletedBefore(p.del, p.insAt) <= f-deletedBefore(p.del, f)
}

func (s *Service) resizeSheetDimensions(ctx context.Context, a resizeArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	// Validate everything before reading the spreadsheet.
	type sized struct {
		sp  span
		px  int
		dim string
	}
	var sizes []sized
	var changes []string
	if !a.ColumnSizes.Empty() {
		var m map[string]any
		if err := a.ColumnSizes.Decode(&m); err != nil {
			return nil, mcp.UserErr(`column_sizes must map column letters to pixel widths, e.g. {"A":200}`)
		}
		keys := sortedKeys(m)
		for _, k := range keys {
			cols, err := columnIndexes("column_sizes", []string{k})
			if err != nil {
				return nil, err
			}
			px, ok := toInt(m[k])
			if !ok || px < 1 || px > 10000 {
				return nil, mcp.UserErr("column_sizes[%q] must be a width in pixels (1-10000)", k)
			}
			for _, sp := range spans(cols, false) {
				sizes = append(sizes, sized{sp, px, "COLUMNS"})
			}
			changes = append(changes, fmt.Sprintf("column %s width %dpx", k, px))
		}
	}
	if !a.RowSizes.Empty() {
		var m map[string]any
		if err := a.RowSizes.Decode(&m); err != nil {
			return nil, mcp.UserErr(`row_sizes must map row numbers to pixel heights, e.g. {"1":40}`)
		}
		for _, k := range sortedKeys(m) {
			r, err := strconv.Atoi(strings.TrimSpace(k))
			if err != nil || r < 1 {
				return nil, mcp.UserErr("row_sizes: %q is not a row number (1 or more)", k)
			}
			px, ok := toInt(m[k])
			if !ok || px < 1 || px > 10000 {
				return nil, mcp.UserErr("row_sizes[%q] must be a height in pixels (1-10000)", k)
			}
			sizes = append(sizes, sized{span{r - 1, r}, px, "ROWS"})
			changes = append(changes, fmt.Sprintf("row %d height %dpx", r, px))
		}
	}
	autoCols, err := columnIndexes("auto_resize_columns", a.AutoResizeColumns)
	if err != nil {
		return nil, err
	}
	autoRows, err := rowIndexes("auto_resize_rows", a.AutoResizeRows)
	if err != nil {
		return nil, err
	}
	if a.FrozenRowCount != nil && *a.FrozenRowCount < 0 || a.FrozenColumnCount != nil && *a.FrozenColumnCount < 0 {
		return nil, mcp.UserErr("frozen_row_count and frozen_column_count must not be negative")
	}
	hideCols, err := columnIndexes("hide_columns", a.HideColumns)
	if err != nil {
		return nil, err
	}
	unhideCols, err := columnIndexes("unhide_columns", a.UnhideColumns)
	if err != nil {
		return nil, err
	}
	hideRows, err := rowIndexes("hide_rows", a.HideRows)
	if err != nil {
		return nil, err
	}
	unhideRows, err := rowIndexes("unhide_rows", a.UnhideRows)
	if err != nil {
		return nil, err
	}
	delRows, err := rowIndexes("delete_rows", a.DeleteRows)
	if err != nil {
		return nil, err
	}
	if len(delRows) > 0 && a.DeleteRowRange != "" {
		return nil, mcp.UserErr("give delete_rows or delete_row_range, not both")
	}
	if r := strings.TrimSpace(a.DeleteRowRange); r != "" {
		from, to, ok := strings.Cut(r, ":")
		if !ok {
			from, to, ok = strings.Cut(r, "-")
		}
		start, err1 := strconv.Atoi(strings.TrimSpace(from))
		end, err2 := strconv.Atoi(strings.TrimSpace(to))
		if !ok || err1 != nil || err2 != nil || start < 1 || end < start {
			return nil, mcp.UserErr("delete_row_range must be \"start:end\" with 1 <= start <= end (e.g. \"5:10\"), got %q", r)
		}
		for i := start - 1; i < end; i++ {
			delRows = append(delRows, i)
		}
	}
	delCols, err := columnIndexes("delete_columns", a.DeleteColumns)
	if err != nil {
		return nil, err
	}
	if a.InsertRows != nil && *a.InsertRows < 1 || a.InsertColumns != nil && *a.InsertColumns < 1 {
		return nil, mcp.UserErr("insert_rows and insert_columns must be at least 1")
	}
	if a.InsertRowsAt != nil && (a.InsertRows == nil || *a.InsertRowsAt < 1) {
		return nil, mcp.UserErr("insert_rows_at needs insert_rows and must be a row number (1 or more)")
	}
	insColAt := -1
	if c := strings.TrimSpace(a.InsertColumnsAt); c != "" {
		if a.InsertColumns == nil {
			return nil, mcp.UserErr("insert_columns_at needs insert_columns")
		}
		var ok bool
		if insColAt, ok = colIndex(strings.ToUpper(c)); !ok {
			return nil, mcp.UserErr("insert_columns_at: %q is not a column letter", c)
		}
	}
	if len(sizes) == 0 && len(autoCols) == 0 && len(autoRows) == 0 && a.FrozenRowCount == nil && a.FrozenColumnCount == nil &&
		len(hideCols) == 0 && len(unhideCols) == 0 && len(hideRows) == 0 && len(unhideRows) == 0 && len(delRows) == 0 &&
		len(delCols) == 0 && a.InsertRows == nil && a.InsertColumns == nil {
		return nil, mcp.UserErr("give at least one change: column_sizes, row_sizes, auto_resize_columns, auto_resize_rows, frozen_row_count, " +
			"frozen_column_count, hide_columns, unhide_columns, hide_rows, unhide_rows, insert_rows, insert_columns, delete_rows, delete_row_range or delete_columns")
	}

	ss, err := s.get(ctx, id, propsFields)
	if err != nil {
		return nil, err
	}
	sh, err := ss.findSheet(a.SheetName)
	if err != nil {
		return nil, err
	}
	sid := sh.Properties.SheetID
	var reqs []any
	for _, z := range sizes {
		reqs = append(reqs, map[string]any{"updateDimensionProperties": map[string]any{
			"range": dimRange(sid, z.dim, z.sp), "properties": map[string]any{"pixelSize": z.px}, "fields": "pixelSize"}})
	}
	for _, d := range []struct {
		idx  []int
		dim  string
		what string
	}{{autoCols, "COLUMNS", "auto-fit columns"}, {autoRows, "ROWS", "auto-fit rows"}} {
		for _, sp := range spans(d.idx, false) {
			reqs = append(reqs, map[string]any{"autoResizeDimensions": map[string]any{"dimensions": dimRange(sid, d.dim, sp)}})
		}
		if len(d.idx) > 0 {
			changes = append(changes, d.what+" "+describeSpans(spans(d.idx, false), d.dim))
		}
	}
	// Sheets refuses any request that leaves a row (column) dimension with no
	// unfrozen row: a freeze of every row, or deleting all unfrozen rows.
	// planDimension simulates the batch in the order it is sent and picks an
	// order that never does; every number still refers to the sheet as it was
	// before the call.
	cur := sh.Properties.GridProperties
	rows := dimPlan{dim: "ROWS", what: "rows", arg: "frozen_row_count", key: "frozenRowCount",
		size: cur.RowCount, frozen: cur.FrozenRowCount, del: spans(delRows, true), insAt: -1, want: a.FrozenRowCount}
	if a.InsertRows != nil {
		rows.insN = *a.InsertRows
		if a.InsertRowsAt != nil {
			rows.insAt, rows.label = *a.InsertRowsAt-1, fmt.Sprintf("row %d", *a.InsertRowsAt)
		}
	}
	cols := dimPlan{dim: "COLUMNS", what: "columns", arg: "frozen_column_count", key: "frozenColumnCount",
		size: cur.ColumnCount, frozen: cur.FrozenColumnCount, del: spans(delCols, true), insAt: insColAt, want: a.FrozenColumnCount,
		label: "column " + strings.ToUpper(strings.TrimSpace(a.InsertColumnsAt))}
	if a.InsertColumns != nil {
		cols.insN = *a.InsertColumns
	}
	plans := []*dimPlan{&rows, &cols}
	for _, p := range plans {
		if err := p.plan(sh.Properties.Title); err != nil {
			return nil, err
		}
		if p.want != nil {
			changes = append(changes, fmt.Sprintf("frozen %s %d", p.what, *p.want))
		}
	}
	freeze := func(early bool) {
		props, fields := map[string]any{}, []string{}
		for _, p := range plans {
			v := p.late
			if early {
				v = p.early
			}
			if v != nil {
				props[p.key] = *v
				fields = append(fields, "gridProperties."+p.key)
			}
		}
		if len(fields) > 0 {
			reqs = append(reqs, map[string]any{"updateSheetProperties": map[string]any{
				"properties": map[string]any{"sheetId": sid, "gridProperties": props}, "fields": strings.Join(fields, ",")}})
		}
	}
	freeze(true)
	for _, d := range []struct {
		idx    []int
		dim    string
		hidden bool
		what   string
	}{{hideCols, "COLUMNS", true, "hid columns"}, {unhideCols, "COLUMNS", false, "unhid columns"},
		{hideRows, "ROWS", true, "hid rows"}, {unhideRows, "ROWS", false, "unhid rows"}} {
		sps := spans(d.idx, false)
		for _, sp := range sps {
			reqs = append(reqs, map[string]any{"updateDimensionProperties": map[string]any{
				"range": dimRange(sid, d.dim, sp), "properties": map[string]any{"hiddenByUser": d.hidden}, "fields": "hiddenByUser"}})
		}
		if len(sps) > 0 {
			changes = append(changes, d.what+" "+describeSpans(sps, d.dim))
		}
	}
	insert := func(p *dimPlan) {
		if p.insN == 0 {
			return
		}
		if p.insAt < 0 {
			reqs = append(reqs, map[string]any{"appendDimension": map[string]any{"sheetId": sid, "dimension": p.dim, "length": p.insN}})
			changes = append(changes, fmt.Sprintf("added %d %s at the end", p.insN, p.what))
			return
		}
		start := p.insAt
		if !p.insertFirst {
			start -= deletedBefore(p.del, p.insAt)
		}
		reqs = append(reqs, map[string]any{"insertDimension": map[string]any{
			"range": dimRange(sid, p.dim, span{start, start + p.insN}), "inheritFromBefore": start > 0}})
		changes = append(changes, fmt.Sprintf("inserted %d %s before %s", p.insN, p.what, p.label))
	}
	// Deletes go bottom-up and normally before the inserts; an insert that
	// must come first (see plan) shifts the deletes below it.
	for _, p := range plans {
		sps := p.del
		if p.insertFirst {
			insert(p)
			if p.insAt >= 0 {
				sps = shiftSpans(sps, p.insAt, p.insN)
			}
		}
		for _, sp := range sps {
			reqs = append(reqs, map[string]any{"deleteDimension": map[string]any{"range": dimRange(sid, p.dim, sp)}})
		}
		if len(p.del) > 0 {
			changes = append(changes, "deleted "+p.what+" "+describeSpans(spans(spanIdx(p.del), false), p.dim))
		}
	}
	for _, p := range plans {
		if !p.insertFirst {
			insert(p)
		}
	}
	freeze(false)
	if _, err := s.batchUpdate(ctx, id, reqs); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "spreadsheet_id": id, "sheet": sh.Properties.Title, "sheet_id": sid, "changes": changes}, nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, ea := strconv.Atoi(keys[i])
		b, eb := strconv.Atoi(keys[j])
		if ea == nil && eb == nil {
			return a < b
		}
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) < len(keys[j])
		}
		return keys[i] < keys[j]
	})
	return keys
}

func spanIdx(sps []span) []int {
	var out []int
	for _, s := range sps {
		for i := s.start; i < s.end; i++ {
			out = append(out, i)
		}
	}
	return out
}

// describeSpans renders spans as "3, 5-7" (rows) or "C, E:G" (columns).
func describeSpans(sps []span, dim string) string {
	var parts []string
	for _, s := range sps {
		if dim == "COLUMNS" {
			if s.end-s.start == 1 {
				parts = append(parts, colName(s.start))
			} else {
				parts = append(parts, colName(s.start)+":"+colName(s.end-1))
			}
			continue
		}
		if s.end-s.start == 1 {
			parts = append(parts, strconv.Itoa(s.start+1))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", s.start+1, s.end))
		}
	}
	return strings.Join(parts, ", ")
}

// ---------------------------------------------------------------------------
// move_sheet_rows

type moveRowsArgs struct {
	SpreadsheetID    string `json:"spreadsheet_id"`
	SourceSheet      string `json:"source_sheet"`
	StartRow         int    `json:"start_row"`
	EndRow           int    `json:"end_row"`
	DestinationSheet string `json:"destination_sheet"`
}

func (s *Service) moveSheetRows(ctx context.Context, a moveRowsArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	if err := ws.Need("source_sheet", a.SourceSheet, "destination_sheet", a.DestinationSheet); err != nil {
		return nil, err
	}
	if a.StartRow < 1 || a.EndRow < a.StartRow {
		return nil, mcp.UserErr("rows are 1-based and end_row must be >= start_row (got %d-%d)", a.StartRow, a.EndRow)
	}
	srcName, dstName := strings.TrimSpace(a.SourceSheet), strings.TrimSpace(a.DestinationSheet)
	if strings.EqualFold(srcName, dstName) {
		return nil, mcp.UserErr("source_sheet and destination_sheet must be different tabs")
	}
	// One round trip: the tab properties, the rows to move and the
	// destination's data (to find its last row with data). The destination
	// is quoted: a bare 'Archive' would mean a named range called Archive.
	srcRange := quoteSheet(srcName) + "!" + strconv.Itoa(a.StartRow) + ":" + strconv.Itoa(a.EndRow)
	q := gapi.Q("majorDimension", "ROWS", "valueRenderOption", "FORMULA", "fields", "valueRanges(range,values)")
	q.Add("ranges", srcRange)
	q.Add("ranges", sheetOnly(dstName))
	resps, err := s.API.Batch(ctx, true,
		&gapi.Request{API: gapi.Sheets, Method: "GET", Path: spreadsheetPath(id), Query: gapi.Q("fields", propsFields)},
		&gapi.Request{API: gapi.Sheets, Method: "GET", Path: gapi.Path("/spreadsheets/%s/values:batchGet", id), Query: q})
	if err != nil {
		return nil, err
	}
	if err := resps[0].Err(); err != nil {
		return nil, err
	}
	var ss spreadsheet
	if err := resps[0].Decode(&ss); err != nil {
		return nil, err
	}
	src, err := ss.findSheet(srcName)
	if err != nil {
		return nil, err
	}
	dst, err := ss.findSheet(dstName)
	if err != nil {
		return nil, err
	}
	// Check the rows against the grid first: reading past it fails with a
	// less helpful "exceeds grid limits".
	sg, dg := src.Properties.GridProperties, dst.Properties.GridProperties
	if sg.RowCount > 0 && a.EndRow > sg.RowCount {
		if a.StartRow > sg.RowCount {
			return nil, mcp.UserErr("%q has only %d rows", src.Properties.Title, sg.RowCount)
		}
		return nil, mcp.UserErr("end_row %d is past the last row of %q (%d rows); use end_row %d or less", a.EndRow, src.Properties.Title, sg.RowCount, sg.RowCount)
	}
	if err := resps[1].Err(); err != nil {
		return nil, err
	}
	var vals struct {
		ValueRanges []valueRange `json:"valueRanges"`
	}
	if err := resps[1].Decode(&vals); err != nil {
		return nil, err
	}
	if len(vals.ValueRanges) != 2 {
		return nil, fmt.Errorf("Google Sheets: batchGet returned %d ranges", len(vals.ValueRanges))
	}
	if width(vals.ValueRanges[0].Values) == 0 {
		return nil, mcp.UserErr("rows %d-%d of %q are empty; nothing to move", a.StartRow, a.EndRow, src.Properties.Title)
	}
	n := a.EndRow - a.StartRow + 1
	pasteAt := len(vals.ValueRanges[1].Values)
	srcID, dstID := src.Properties.SheetID, dst.Properties.SheetID
	var reqs []any
	if need := pasteAt + n - dg.RowCount; need > 0 {
		reqs = append(reqs, map[string]any{"appendDimension": map[string]any{"sheetId": dstID, "dimension": "ROWS", "length": need}})
	}
	if need := sg.ColumnCount - dg.ColumnCount; need > 0 {
		reqs = append(reqs, map[string]any{"appendDimension": map[string]any{"sheetId": dstID, "dimension": "COLUMNS", "length": need}})
	}
	// Cut and paste (not copy): references elsewhere to the moved cells follow
	// them, so deleting the emptied source rows afterwards leaves no #REF!.
	// The batch is applied atomically: all of it or nothing.
	source := gridRange{SheetID: srcID, StartRowIndex: intp(a.StartRow - 1), EndRowIndex: intp(a.EndRow)}
	if sg.ColumnCount > 0 {
		source.StartColumnIndex, source.EndColumnIndex = intp(0), intp(sg.ColumnCount)
	}
	reqs = append(reqs, map[string]any{"cutPaste": map[string]any{
		"source":      source,
		"destination": map[string]any{"sheetId": dstID, "rowIndex": pasteAt, "columnIndex": 0},
		"pasteType":   "PASTE_NORMAL",
	}})
	// Sheets refuses to delete every unfrozen row of a tab (deleted frozen
	// rows leave the frozen area with them). When the moved rows are all the
	// unfrozen ones, the last of them stays behind, emptied by the cut.
	del, note := span{a.StartRow - 1, a.EndRow}, ""
	if f := min(sg.FrozenRowCount, sg.RowCount); sg.RowCount > 0 && sg.RowCount-f-max(0, del.end-max(del.start, f)) < 1 {
		del.end--
		note = fmt.Sprintf("the moved rows were all the unfrozen rows of %q, and a sheet keeps at least one: the last of them was emptied but not deleted "+
			"(it is now row %d)", src.Properties.Title, del.start+1)
	}
	if del.end > del.start {
		reqs = append(reqs, map[string]any{"deleteDimension": map[string]any{"range": dimRange(srcID, "ROWS", del)}})
	}
	if _, err := s.batchUpdate(ctx, id, reqs); err != nil {
		return nil, err
	}
	out := map[string]any{
		"moved": true, "spreadsheet_id": id, "rows": n,
		"from": quoteSheet(src.Properties.Title) + "!" + strconv.Itoa(a.StartRow) + ":" + strconv.Itoa(a.EndRow),
		"to":   quoteSheet(dst.Properties.Title) + "!" + strconv.Itoa(pasteAt+1) + ":" + strconv.Itoa(pasteAt+n),
	}
	if note != "" {
		out["note"] = note
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// manage_named_range

type namedRangeArgs struct {
	SpreadsheetID string `json:"spreadsheet_id"`
	Action        string `json:"action"`
	Name          string `json:"name"`
	RangeName     string `json:"range_name"`
	NamedRangeID  string `json:"named_range_id"`
	NewName       string `json:"new_name"`
	NewRange      string `json:"new_range"`
}

func namedRangeList(nrs []namedRange, titles map[int]string) []map[string]any {
	out := make([]map[string]any, 0, len(nrs))
	for _, nr := range nrs {
		out = append(out, map[string]any{"named_range_id": nr.NamedRangeID, "name": nr.Name, "range": nr.Range.a1(titles)})
	}
	return out
}

func findNamedRange(nrs []namedRange, id, name string) *namedRange {
	id, name = strings.TrimSpace(id), strings.TrimSpace(name)
	for i := range nrs {
		if id != "" && nrs[i].NamedRangeID == id {
			return &nrs[i]
		}
	}
	if name == "" {
		return nil
	}
	for i := range nrs {
		if nrs[i].Name == name {
			return &nrs[i]
		}
	}
	for i := range nrs {
		if strings.EqualFold(nrs[i].Name, name) {
			return &nrs[i]
		}
	}
	return nil
}

func (s *Service) manageNamedRange(ctx context.Context, a namedRangeArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if err := ws.OneOf("action", action, "list", "create", "update", "delete"); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(a.Name)
	switch action {
	case "create":
		if err := ws.Need("name", name, "range_name", a.RangeName); err != nil {
			return nil, err
		}
	case "update":
		if strings.TrimSpace(a.NewName) == "" && strings.TrimSpace(a.NewRange) == "" {
			return nil, mcp.UserErr("update needs new_name and/or new_range")
		}
		fallthrough
	case "delete":
		if strings.TrimSpace(a.NamedRangeID) == "" && name == "" {
			return nil, mcp.UserErr("%s needs named_range_id or name to find the named range", action)
		}
	}
	if action == "delete" && strings.TrimSpace(a.NamedRangeID) != "" {
		nrID := strings.TrimSpace(a.NamedRangeID)
		if _, err := s.batchUpdate(ctx, id, []any{map[string]any{"deleteNamedRange": map[string]any{"namedRangeId": nrID}}}); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "spreadsheet_id": id, "named_range_id": nrID}, nil
	}
	ss, err := s.get(ctx, id, resolveFields)
	if err != nil {
		return nil, err
	}
	titles := ss.titles()
	switch action {
	case "list":
		return map[string]any{"spreadsheet_id": id, "named_ranges": namedRangeList(ss.NamedRanges, titles), "count": len(ss.NamedRanges)}, nil
	case "create":
		r, err := parseA1(a.RangeName)
		if err != nil {
			return nil, mcp.UserErr("range_name: %s", userText(err))
		}
		sh, err := ss.findSheet(r.Sheet)
		if err != nil {
			return nil, err
		}
		g := r.grid(sh.Properties.SheetID)
		replies, err := s.batchUpdate(ctx, id, []any{map[string]any{"addNamedRange": map[string]any{"namedRange": map[string]any{"name": name, "range": g}}}})
		if err != nil {
			return nil, err
		}
		var added struct {
			NamedRange namedRange `json:"namedRange"`
		}
		_ = reply(replies, 0, "addNamedRange", &added)
		return map[string]any{"created": true, "spreadsheet_id": id, "named_range_id": added.NamedRange.NamedRangeID, "name": name, "range": g.a1(titles)}, nil
	}
	nr := findNamedRange(ss.NamedRanges, a.NamedRangeID, name)
	if nr == nil {
		return nil, mcp.UserErr("named range %q not found; the spreadsheet has %d named range(s) (use action=list)", firstNonEmpty(a.NamedRangeID, name), len(ss.NamedRanges))
	}
	if action == "delete" {
		if _, err := s.batchUpdate(ctx, id, []any{map[string]any{"deleteNamedRange": map[string]any{"namedRangeId": nr.NamedRangeID}}}); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "spreadsheet_id": id, "named_range_id": nr.NamedRangeID, "name": nr.Name}, nil
	}
	upd := map[string]any{"namedRangeId": nr.NamedRangeID}
	var fields []string
	out := map[string]any{"updated": true, "spreadsheet_id": id, "named_range_id": nr.NamedRangeID, "name": nr.Name, "range": nr.Range.a1(titles)}
	if n := strings.TrimSpace(a.NewName); n != "" && n != nr.Name {
		upd["name"], out["name"] = n, n
		fields = append(fields, "name")
	}
	if strings.TrimSpace(a.NewRange) != "" {
		r, err := parseA1(a.NewRange)
		if err != nil {
			return nil, mcp.UserErr("new_range: %s", userText(err))
		}
		sh, err := ss.findSheet(r.Sheet)
		if err != nil {
			return nil, err
		}
		g := r.grid(sh.Properties.SheetID)
		upd["range"], out["range"] = g, g.a1(titles)
		fields = append(fields, "range")
	}
	if len(fields) == 0 {
		return nil, mcp.UserErr("nothing to change: new_name is the current name")
	}
	req := map[string]any{"updateNamedRange": map[string]any{"namedRange": upd, "fields": strings.Join(fields, ",")}}
	if _, err := s.batchUpdate(ctx, id, []any{req}); err != nil {
		return nil, err
	}
	return out, nil
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

package sheets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

const (
	// maxGridCells bounds includeGridData reads (notes, links, chips,
	// validation, error details): those answers carry an object per cell.
	maxGridCells = 5000
	// maxDetails bounds each per-cell detail list in tool output.
	maxDetails = 100
)

// userText is the message an error shows the model.
func userText(err error) string {
	var ufe mcp.UserFacingError
	if errors.As(err, &ufe) {
		return ufe.UserFacing()
	}
	return err.Error()
}

// all performs requests in one round trip (a batch when there are several)
// and fails on the first Google error.
func (s *Service) all(ctx context.Context, parallel bool, reqs ...*gapi.Request) ([]*gapi.Response, error) {
	if len(reqs) == 1 {
		r, err := s.API.Do(ctx, reqs[0])
		if err != nil {
			return nil, err
		}
		return []*gapi.Response{r}, nil
	}
	resps, err := s.API.Batch(ctx, parallel, reqs...)
	if err != nil {
		return nil, err
	}
	for _, r := range resps {
		if err := r.Err(); err != nil {
			return nil, err
		}
	}
	return resps, nil
}

// ---------------------------------------------------------------------------
// create_spreadsheet

type createArgs struct {
	Title      string        `json:"title"`
	SheetNames ws.StringList `json:"sheet_names"`
	FolderID   string        `json:"folder_id"`
}

func (s *Service) createSpreadsheet(ctx context.Context, a createArgs) (any, error) {
	if err := ws.Need("title", a.Title); err != nil {
		return nil, err
	}
	folder := ws.IDFromURL(a.FolderID)
	if folder != "" && folder != "root" {
		if err := ws.CheckID("folder_id", folder); err != nil {
			return nil, err
		}
	}
	body := map[string]any{"properties": map[string]any{"title": a.Title}}
	if len(a.SheetNames) > 0 {
		seen := map[string]bool{}
		var tabs []any
		for _, n := range a.SheetNames {
			n = strings.TrimSpace(n)
			if n == "" {
				return nil, mcp.UserErr("sheet_names must not contain empty names")
			}
			if seen[strings.ToLower(n)] {
				return nil, mcp.UserErr("sheet_names has %q twice (tab names are unique, ignoring case)", n)
			}
			seen[strings.ToLower(n)] = true
			tabs = append(tabs, map[string]any{"properties": map[string]any{"title": n}})
		}
		body["sheets"] = tabs
	}
	var ss spreadsheet
	q := gapi.Q("fields", "spreadsheetId,spreadsheetUrl,properties(title,locale,timeZone),sheets(properties(sheetId,title))")
	if err := s.API.Post(ctx, gapi.Sheets, "/spreadsheets", q, body, &ss); err != nil {
		return nil, err
	}
	out := map[string]any{
		"created": true, "spreadsheet_id": ss.SpreadsheetID, "title": ss.Properties.Title, "url": ss.SpreadsheetURL,
		"locale": ss.Properties.Locale, "time_zone": ss.Properties.TimeZone, "sheets": tabList(ss.Sheets),
	}
	if folder != "" && folder != "root" {
		if err := s.MoveToFolder(ctx, ss.SpreadsheetID, folder); err != nil {
			out["folder_error"] = "the spreadsheet was created in My Drive but could not be moved to the folder: " + userText(err)
		} else {
			out["folder_id"] = folder
		}
	}
	return out, nil
}

func tabList(sheets []sheet) []map[string]any {
	out := make([]map[string]any, 0, len(sheets))
	for _, sh := range sheets {
		out = append(out, map[string]any{"sheet_id": sh.Properties.SheetID, "title": sh.Properties.Title})
	}
	return out
}

// ---------------------------------------------------------------------------
// list_spreadsheets

type listArgs struct {
	Query      string `json:"query"`
	MaxResults int    `json:"max_results"`
	PageToken  string `json:"page_token"`
	Corpora    string `json:"corpora"`
	DriveID    string `json:"drive_id"`
}

func (s *Service) listSpreadsheets(ctx context.Context, a listArgs) (any, error) {
	corpora := a.Corpora
	if corpora == "" {
		corpora = "allDrives"
	}
	if err := ws.OneOf("corpora", corpora, "user", "domain", "drive", "allDrives"); err != nil {
		return nil, err
	}
	if corpora == "drive" && a.DriveID == "" {
		return nil, mcp.UserErr("corpora \"drive\" needs drive_id")
	}
	q := "mimeType = " + ws.QuoteQuery(ws.MimeSheet)
	if t := strings.TrimSpace(a.Query); t != "" {
		q += " and name contains " + ws.QuoteQuery(t)
	}
	list, err := s.ListFiles(ctx, ws.ListOptions{
		Query: q, PageSize: ws.Clamp(a.MaxResults, 25, 1, 1000), PageToken: a.PageToken, OrderBy: "modifiedTime desc",
		DriveID: a.DriveID, Corpora: corpora, AllDrives: true,
		Fields: "id,name,modifiedTime,webViewLink,owners(displayName,emailAddress)",
	})
	if err != nil {
		return nil, err
	}
	files := make([]map[string]any, 0, len(list.Files))
	for _, f := range list.Files {
		m := map[string]any{"spreadsheet_id": f.ID, "name": f.Name, "modified_time": f.ModifiedTime, "url": f.WebViewLink}
		if len(f.Owners) > 0 {
			m["owner"] = strings.TrimSpace(f.Owners[0].DisplayName + " <" + f.Owners[0].EmailAddress + ">")
		}
		files = append(files, m)
	}
	out := map[string]any{"spreadsheets": files, "count": len(files)}
	if list.NextPageToken != "" {
		out["next_page_token"] = list.NextPageToken
	}
	if list.Incomplete {
		out["incomplete_search"] = true
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// get_spreadsheet_info

type idArgs struct {
	SpreadsheetID string `json:"spreadsheet_id"`
}

const infoFields = "spreadsheetId,spreadsheetUrl,properties(title,locale,timeZone)," +
	"sheets(properties(sheetId,title,index,sheetType,hidden,rightToLeft,tabColorStyle,gridProperties(rowCount,columnCount,frozenRowCount,frozenColumnCount,hideGridlines))," +
	"conditionalFormats,tables(tableId,name,range),charts(chartId,spec(title)))," +
	"namedRanges(namedRangeId,name,range)"

func (s *Service) getSpreadsheetInfo(ctx context.Context, a idArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	ss, err := s.get(ctx, id, infoFields)
	if err != nil {
		return nil, err
	}
	titles := ss.titles()
	tabs := make([]map[string]any, 0, len(ss.Sheets))
	for _, sh := range ss.Sheets {
		p := sh.Properties
		m := map[string]any{"sheet_id": p.SheetID, "title": p.Title, "index": p.Index}
		if p.SheetType != "" && p.SheetType != "GRID" {
			m["type"] = p.SheetType
		}
		if gp := p.GridProperties; gp.RowCount > 0 || gp.ColumnCount > 0 {
			m["rows"], m["columns"] = gp.RowCount, gp.ColumnCount
		}
		if n := p.GridProperties.FrozenRowCount; n > 0 {
			m["frozen_rows"] = n
		}
		if n := p.GridProperties.FrozenColumnCount; n > 0 {
			m["frozen_columns"] = n
		}
		if p.GridProperties.HideGridlines {
			m["gridlines_hidden"] = true
		}
		if p.Hidden {
			m["hidden"] = true
		}
		if p.RightToLeft {
			m["right_to_left"] = true
		}
		if c := hexColor(p.TabColorStyle); c != "" {
			m["tab_color"] = c
		}
		if len(sh.Tables) > 0 {
			var ts []map[string]any
			for _, t := range sh.Tables {
				ts = append(ts, map[string]any{"table_id": t.TableID, "name": t.Name, "range": t.Range.a1(titles)})
			}
			m["tables"] = ts
		}
		if len(sh.Charts) > 0 {
			var cs []map[string]any
			for _, c := range sh.Charts {
				cs = append(cs, map[string]any{"chart_id": c.ChartID, "title": c.Spec.Title})
			}
			m["charts"] = cs
		}
		if len(sh.ConditionalFormats) > 0 {
			m["conditional_formats"] = ruleSummaries(sh.ConditionalFormats, titles)
		}
		tabs = append(tabs, m)
	}
	out := map[string]any{
		"spreadsheet_id": ss.SpreadsheetID, "title": ss.Properties.Title, "url": ss.SpreadsheetURL,
		"locale": ss.Properties.Locale, "time_zone": ss.Properties.TimeZone, "sheets": tabs,
	}
	if len(ss.NamedRanges) > 0 {
		out["named_ranges"] = namedRangeList(ss.NamedRanges, titles)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// read_sheet_values

type readArgs struct {
	SpreadsheetID     string `json:"spreadsheet_id"`
	RangeName         string `json:"range_name"`
	MaxRows           int    `json:"max_rows"`
	ValueRenderOption string `json:"value_render_option"`
	IncludeFormulas   bool   `json:"include_formulas"`
	IncludeNotes      bool   `json:"include_notes"`
	IncludeHyperlinks bool   `json:"include_hyperlinks"`
	IncludeChips      bool   `json:"include_smart_chips"`
	IncludeValidation bool   `json:"include_validation"`
	Offset            int    `json:"offset"`
	MaxChars          int    `json:"max_chars"`
}

// cellValue is a cell as text: strings as they are, numbers and booleans as
// their JSON text (UNFORMATTED_VALUE).
type cellValue string

func (c *cellValue) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*c = cellValue(s)
		return nil
	}
	if string(b) == "null" {
		*c = ""
		return nil
	}
	*c = cellValue(b)
	return nil
}

type valueRange struct {
	Range  string        `json:"range"`
	Values [][]cellValue `json:"values"`
}

// width is the number of columns up to the last non-empty cell of any row.
func width(values [][]cellValue) int {
	w := 0
	for _, row := range values {
		n := len(row)
		for n > w && row[n-1] == "" {
			n--
		}
		w = max(w, n)
	}
	return w
}

// isErrorToken spots Sheets error results (#REF!, #N/A, #NAME?, ...).
func isErrorToken(v string) bool {
	v = strings.ToUpper(strings.TrimSpace(v))
	return strings.HasPrefix(v, "#") && (v == "#N/A" || strings.HasSuffix(v, "!") || strings.HasSuffix(v, "?"))
}

func hasErrors(values [][]cellValue) bool {
	for _, row := range values {
		for _, c := range row {
			if isErrorToken(string(c)) {
				return true
			}
		}
	}
	return false
}

var tsvEscaper = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\r", `\r`, "\n", `\n`)

// renderRows writes a header with the column letters, then one line per
// non-empty row: the sheet row number and the tab-separated cells.
func renderRows(values [][]cellValue, startRow, startCol int) (text string, escaped bool) {
	var b strings.Builder
	w := width(values)
	b.WriteString("#")
	for c := 0; c < w; c++ {
		b.WriteString("\t" + colName(startCol+c))
	}
	for i, row := range values {
		n := len(row)
		for n > 0 && row[n-1] == "" {
			n--
		}
		if n == 0 {
			continue
		}
		b.WriteString("\n" + strconv.Itoa(startRow+i+1))
		for _, c := range row[:n] {
			e := tsvEscaper.Replace(string(c))
			escaped = escaped || e != string(c)
			b.WriteString("\t" + e)
		}
	}
	return b.String(), escaped
}

func (s *Service) readSheetValues(ctx context.Context, a readArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	render := a.ValueRenderOption
	if render == "" {
		render = "FORMATTED_VALUE"
	}
	if err := ws.OneOf("value_render_option", render, "FORMATTED_VALUE", "UNFORMATTED_VALUE", "FORMULA"); err != nil {
		return nil, err
	}
	maxRows := ws.Clamp(a.MaxRows, 1000, 1, 10000)
	maxChars := ws.Clamp(a.MaxChars, 40000, 1000, 200000)
	if a.Offset < 0 {
		return nil, mcp.UserErr("offset must not be negative")
	}
	requested := strings.TrimSpace(a.RangeName)
	fetch, clamped, resolved := requested, false, ""
	switch {
	case requested == "":
		fetch = "1:" + strconv.Itoa(maxRows)
	case isBareName(requested):
		// A named range or a tab name: look it up first (as Google does, the
		// named range wins) so the read is bounded to max_rows like A1 ranges.
		ss, err := s.get(ctx, id, resolveFields)
		if err != nil {
			return nil, err
		}
		if g, _, rerr := ss.resolve("range_name", requested); rerr == nil {
			resolved = g.a1(ss.titles())
			fetch, clamped = clampRows(resolved, maxRows)
		} // else unknown here: Google gives its own answer (rows are cut below)
	default:
		fetch, clamped = clampRows(requested, maxRows)
	}

	q := gapi.Q("valueRenderOption", render, "majorDimension", "ROWS")
	if render == "UNFORMATTED_VALUE" {
		q.Set("dateTimeRenderOption", "FORMATTED_STRING")
	}
	reqs := []*gapi.Request{{API: gapi.Sheets, Method: "GET", Path: valuesPath(id, fetch, ""), Query: q}}
	wantFormulas := a.IncludeFormulas && render != "FORMULA"
	if wantFormulas {
		reqs = append(reqs, &gapi.Request{API: gapi.Sheets, Method: "GET", Path: valuesPath(id, fetch, ""),
			Query: gapi.Q("valueRenderOption", "FORMULA", "majorDimension", "ROWS")})
	}
	resps, err := s.all(ctx, true, reqs...)
	if err != nil {
		return nil, err
	}
	var vr, fr valueRange
	if err := resps[0].Decode(&vr); err != nil {
		return nil, err
	}
	if wantFormulas {
		if err := resps[1].Decode(&fr); err != nil {
			return nil, err
		}
	}

	var note string
	switch {
	case requested == "":
		note = fmt.Sprintf("No range_name was given: read rows 1-%d of the first visible sheet.", maxRows)
	case clamped:
		note = fmt.Sprintf("The range was limited to %s (max_rows %d); read a later row window to continue.", fetch, maxRows)
	}
	if resolved != "" {
		note = strings.TrimSpace(fmt.Sprintf("range_name %q refers to %s. %s", requested, resolved, note))
	}
	if len(vr.Values) > maxRows { // a name only Google knows could not be bounded before reading
		vr.Values = vr.Values[:maxRows]
		note = fmt.Sprintf("Only the first %d rows are shown (max_rows); read a later row window (A1 notation) to continue.", maxRows)
		// Formulas and cell details cover the same window as the values.
		if window, ok := clampRows(vr.Range, maxRows); ok {
			vr.Range = window
		}
	}
	if len(fr.Values) > maxRows {
		fr.Values = fr.Values[:maxRows]
	}
	meta := map[string]any{"spreadsheet_id": id, "range": vr.Range}
	if note != "" {
		meta["note"] = note
	}
	_, startRow, startCol, ok := startOf(vr.Range)
	if !ok {
		startRow, startCol = 0, 0
	}
	cols := width(vr.Values)
	meta["rows"], meta["columns"] = len(vr.Values), cols

	if wantFormulas { // with FORMULA rendering the text itself shows them
		var formulas cappedList
		for i, row := range fr.Values {
			for j, c := range row {
				if strings.HasPrefix(string(c), "=") {
					formulas.add(map[string]any{"cell": cellA1("", startRow+i, startCol+j), "formula": string(c)})
				}
			}
		}
		formulas.put(meta, "formulas")
	}

	needErrors := render == "FORMATTED_VALUE" && hasErrors(vr.Values)
	if a.IncludeNotes || a.IncludeHyperlinks || a.IncludeChips || a.IncludeValidation || needErrors {
		s.addGridDetails(ctx, id, vr, cols, gridWants{
			notes: a.IncludeNotes, links: a.IncludeHyperlinks, chips: a.IncludeChips, validation: a.IncludeValidation, errors: needErrors,
		}, meta)
	}

	if len(vr.Values) == 0 {
		meta["text_chars"] = 0
		meta["empty"] = true
		return ws.TextResult(meta, "")
	}
	text, escaped := renderRows(vr.Values, startRow, startCol)
	meta["format"] = "First line: column letters. Then one line per row with data: the sheet row number, then the row's cells separated by tabs (empty rows are left out)."
	if escaped {
		meta["format"] = meta["format"].(string) + ` Tabs, line breaks and backslashes inside a cell are shown as \t, \n, \r and \\.`
	}
	page, pmeta, err := ws.Page(text, a.Offset, maxChars)
	if err != nil {
		return nil, err
	}
	for k, v := range pmeta {
		meta[k] = v
	}
	return ws.TextResult(meta, page)
}

func nonNil(l []map[string]any) []map[string]any {
	if l == nil {
		return []map[string]any{}
	}
	return l
}

// ---------------------------------------------------------------------------
// Per-cell details through spreadsheets.get with includeGridData.

type gridWants struct{ notes, links, chips, validation, errors bool }

type cellData struct {
	Note           string `json:"note"`
	Hyperlink      string `json:"hyperlink"`
	TextFormatRuns []struct {
		Format struct {
			Link *struct {
				URI string `json:"uri"`
			} `json:"link"`
		} `json:"format"`
	} `json:"textFormatRuns"`
	ChipRuns []struct {
		Chip struct {
			RichLinkProperties *struct {
				URI      string `json:"uri"`
				MimeType string `json:"mimeType"`
			} `json:"richLinkProperties"`
			PersonProperties *struct {
				Email string `json:"email"`
			} `json:"personProperties"`
		} `json:"chip"`
	} `json:"chipRuns"`
	DataValidation *struct {
		Condition    condition `json:"condition"`
		Strict       bool      `json:"strict"`
		InputMessage string    `json:"inputMessage"`
	} `json:"dataValidation"`
	EffectiveValue *struct {
		ErrorValue *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errorValue"`
	} `json:"effectiveValue"`
}

type gridResponse struct {
	Sheets []struct {
		Data []struct {
			StartRow    int `json:"startRow"`
			StartColumn int `json:"startColumn"`
			RowData     []struct {
				Values []cellData `json:"values"`
			} `json:"rowData"`
		} `json:"data"`
	} `json:"sheets"`
}

// fetchGrid reads per-cell fields (e.g. "note,hyperlink") for one A1 range.
func (s *Service) fetchGrid(ctx context.Context, id, rangeA1, cellFields string) (*gridResponse, error) {
	q := gapi.Q("ranges", rangeA1, "includeGridData", "true",
		"fields", "sheets(data(startRow,startColumn,rowData(values("+cellFields+"))))")
	var g gridResponse
	if err := s.API.Get(ctx, gapi.Sheets, spreadsheetPath(id), q, &g); err != nil {
		return nil, err
	}
	return &g, nil
}

// each calls fn for every cell of a grid response with its zero-based position.
func (g *gridResponse) each(fn func(row, col int, c *cellData)) {
	for _, sh := range g.Sheets {
		for _, d := range sh.Data {
			for i := range d.RowData {
				for j := range d.RowData[i].Values {
					fn(d.StartRow+i, d.StartColumn+j, &d.RowData[i].Values[j])
				}
			}
		}
	}
}

// cappedList collects up to maxDetails entries and counts the rest.
type cappedList struct {
	items []map[string]any
	more  int
}

func (l *cappedList) add(m map[string]any) {
	if len(l.items) < maxDetails {
		l.items = append(l.items, m)
	} else {
		l.more++
	}
}

func (l *cappedList) put(meta map[string]any, key string) {
	meta[key] = nonNil(l.items)
	if l.more > 0 {
		meta[key+"_more"] = l.more
	}
}

func (s *Service) addGridDetails(ctx context.Context, id string, vr valueRange, cols int, w gridWants, meta map[string]any) {
	target := tightRange(vr.Range, len(vr.Values), cols)
	if w.validation { // validation often sits on empty cells that values leave out
		if n, ok := cellCount(vr.Range); ok && n <= maxGridCells {
			target = vr.Range
		}
	}
	if target == "" {
		return
	}
	if n, ok := cellCount(target); !ok || n > maxGridCells {
		meta["details_skipped"] = fmt.Sprintf("Notes, links, smart chips, validation and error details are read for at most %d cells; %s is larger, so pass a smaller range_name.", maxGridCells, target)
		return
	}
	var fields []string
	if w.notes {
		fields = append(fields, "note")
	}
	if w.links {
		fields = append(fields, "hyperlink", "textFormatRuns(format(link(uri)))")
	}
	if w.chips {
		fields = append(fields, "chipRuns")
	}
	if w.validation {
		fields = append(fields, "dataValidation")
	}
	if w.errors {
		fields = append(fields, "effectiveValue(errorValue(type,message))")
	}
	g, err := s.fetchGrid(ctx, id, target, strings.Join(fields, ","))
	if err != nil {
		meta["details_error"] = userText(err)
		return
	}
	var notes, links, chips, errs cappedList
	type run struct {
		col, start, end int
		key, rule       string
	}
	var runs []*run
	open := map[string]*run{}
	g.each(func(row, col int, c *cellData) {
		ref := cellA1("", row, col)
		if w.notes && c.Note != "" {
			notes.add(map[string]any{"cell": ref, "note": c.Note})
		}
		if w.links {
			seen := map[string]bool{}
			addLink := func(u string) {
				if u != "" && !seen[u] {
					seen[u] = true
					links.add(map[string]any{"cell": ref, "url": u})
				}
			}
			addLink(c.Hyperlink)
			for _, r := range c.TextFormatRuns {
				if r.Format.Link != nil {
					addLink(r.Format.Link.URI)
				}
			}
		}
		if w.chips {
			for _, r := range c.ChipRuns {
				switch {
				case r.Chip.RichLinkProperties != nil:
					rl := r.Chip.RichLinkProperties
					chip := map[string]any{"cell": ref, "type": richLinkType(rl.URI), "uri": rl.URI}
					if rl.MimeType != "" {
						chip["mime_type"] = rl.MimeType
					}
					chips.add(chip)
				case r.Chip.PersonProperties != nil:
					chips.add(map[string]any{"cell": ref, "type": "person", "email": r.Chip.PersonProperties.Email})
				}
			}
		}
		if w.errors && c.EffectiveValue != nil && c.EffectiveValue.ErrorValue != nil {
			e := c.EffectiveValue.ErrorValue
			errs.add(map[string]any{"cell": ref, "type": e.Type, "message": e.Message})
		}
		if w.validation && c.DataValidation != nil {
			dv := c.DataValidation
			rule := describeCondition(dv.Condition)
			if dv.Strict {
				rule += " (strict)"
			}
			if dv.InputMessage != "" {
				rule += " (help: " + strconv.Quote(dv.InputMessage) + ")"
			}
			key := strconv.Itoa(col) + "\x00" + rule
			if r := open[key]; r != nil && r.end == row-1 {
				r.end = row
				return
			}
			r := &run{col: col, start: row, end: row, key: key, rule: rule}
			open[key] = r
			runs = append(runs, r)
		}
	})
	if w.notes {
		notes.put(meta, "notes")
	}
	if w.links {
		links.put(meta, "hyperlinks")
	}
	if w.chips {
		chips.put(meta, "smart_chips")
	}
	if w.errors {
		errs.put(meta, "cell_errors")
	}
	if w.validation {
		var vl cappedList
		for _, r := range runs {
			vl.add(map[string]any{"range": boundsA1(r.col, r.start, r.col, r.end), "rule": r.rule})
		}
		vl.put(meta, "validation")
	}
}

// ---------------------------------------------------------------------------
// modify_sheet_values

type modifyArgs struct {
	SpreadsheetID    string          `json:"spreadsheet_id"`
	RangeName        string          `json:"range_name"`
	Values           ws.JSONArg      `json:"values"`
	ValueInputOption string          `json:"value_input_option"`
	Append           bool            `json:"append"`
	ClearValues      bool            `json:"clear_values"`
	SourceRange      string          `json:"source_range"`
	PasteType        string          `json:"paste_type"`
	Chips            json.RawMessage `json:"chips"`
	ChipType         string          `json:"chip_type"`
}

var pasteTypes = []string{"PASTE_NORMAL", "PASTE_VALUES", "PASTE_FORMAT", "PASTE_NO_BORDERS", "PASTE_FORMULA",
	"PASTE_DATA_VALIDATION", "PASTE_CONDITIONAL_FORMATTING"}

// parseRows decodes a 2D array of scalar cells, keeping numbers exact.
func parseRows(name string, arg ws.JSONArg) ([][]any, error) {
	var rows []json.RawMessage
	if err := arg.Decode(&rows); err != nil {
		return nil, mcp.UserErr("%s must be a 2D array of rows, e.g. [[\"Name\",\"Score\"],[\"Ada\",95]]", name)
	}
	if len(rows) == 0 {
		return nil, mcp.UserErr("%s is empty", name)
	}
	out := make([][]any, len(rows))
	for i, raw := range rows {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var cells []any
		if err := dec.Decode(&cells); err != nil {
			return nil, mcp.UserErr("%s row %d must be an array of cells (a 2D array like [[\"a\",\"b\"]] is expected)", name, i)
		}
		for j, c := range cells {
			switch c.(type) {
			case string, json.Number, bool, nil:
			default:
				return nil, mcp.UserErr("%s[%d][%d] must be a string, number, boolean or null", name, i, j)
			}
		}
		if cells == nil {
			cells = []any{}
		}
		out[i] = cells
	}
	return out, nil
}

type updateResult struct {
	UpdatedRange   string      `json:"updatedRange"`
	UpdatedRows    int         `json:"updatedRows"`
	UpdatedColumns int         `json:"updatedColumns"`
	UpdatedCells   int         `json:"updatedCells"`
	UpdatedData    *valueRange `json:"updatedData"`
}

func (s *Service) modifySheetValues(ctx context.Context, a modifyArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	if err := ws.Need("range_name", a.RangeName); err != nil {
		return nil, err
	}
	hasChips := len(a.Chips) > 0 && string(a.Chips) != "null"
	modes := 0
	for _, on := range []bool{!a.Values.Empty(), a.ClearValues, strings.TrimSpace(a.SourceRange) != "", hasChips} {
		if on {
			modes++
		}
	}
	if modes != 1 {
		return nil, mcp.UserErr("give exactly one of values, clear_values=true, source_range or chips")
	}
	if a.Append && a.Values.Empty() {
		return nil, mcp.UserErr("append needs values")
	}
	switch {
	case a.ClearValues:
		var out struct {
			ClearedRange string `json:"clearedRange"`
		}
		if err := s.API.Post(ctx, gapi.Sheets, valuesPath(id, a.RangeName, "clear"), nil, map[string]any{}, &out); err != nil {
			return nil, err
		}
		return map[string]any{"cleared": true, "spreadsheet_id": id, "cleared_range": out.ClearedRange}, nil
	case strings.TrimSpace(a.SourceRange) != "":
		return s.copyPaste(ctx, id, a)
	case hasChips:
		return s.writeChips(ctx, id, a)
	}

	rows, err := parseRows("values", a.Values)
	if err != nil {
		return nil, err
	}
	input := a.ValueInputOption
	if input == "" {
		input = "USER_ENTERED"
	}
	if err := ws.OneOf("value_input_option", input, "USER_ENTERED", "RAW"); err != nil {
		return nil, err
	}
	q := gapi.Q("valueInputOption", input, "includeValuesInResponse", "true", "responseValueRenderOption", "FORMATTED_VALUE")
	body := map[string]any{"majorDimension": "ROWS", "values": rows}
	var res updateResult
	out := map[string]any{"spreadsheet_id": id}
	if a.Append {
		q.Set("insertDataOption", "INSERT_ROWS")
		var ar struct {
			TableRange string       `json:"tableRange"`
			Updates    updateResult `json:"updates"`
		}
		if err := s.API.Post(ctx, gapi.Sheets, valuesPath(id, a.RangeName, "append"), q, body, &ar); err != nil {
			return nil, err
		}
		res = ar.Updates
		out["appended"] = true
		if ar.TableRange != "" {
			out["table_range"] = ar.TableRange
		}
	} else {
		if err := s.API.Put(ctx, gapi.Sheets, valuesPath(id, a.RangeName, ""), q, body, &res); err != nil {
			return nil, err
		}
		out["updated"] = true
	}
	out["updated_range"], out["updated_rows"], out["updated_columns"], out["updated_cells"] =
		res.UpdatedRange, res.UpdatedRows, res.UpdatedColumns, res.UpdatedCells
	if res.UpdatedData != nil && hasErrors(res.UpdatedData.Values) {
		out["warning"] = "Some written cells show errors (e.g. #REF!, #NAME?); check the formulas."
		target := tightRange(res.UpdatedData.Range, len(res.UpdatedData.Values), width(res.UpdatedData.Values))
		if n, ok := cellCount(target); ok && n <= maxGridCells {
			if g, err := s.fetchGrid(ctx, id, target, "effectiveValue(errorValue(type,message))"); err == nil {
				var errs cappedList
				g.each(func(row, col int, c *cellData) {
					if c.EffectiveValue != nil && c.EffectiveValue.ErrorValue != nil {
						errs.add(map[string]any{"cell": cellA1("", row, col), "type": c.EffectiveValue.ErrorValue.Type, "message": c.EffectiveValue.ErrorValue.Message})
					}
				})
				errs.put(out, "cell_errors")
			}
		}
	}
	return out, nil
}

func (s *Service) copyPaste(ctx context.Context, id string, a modifyArgs) (any, error) {
	paste := strings.ToUpper(strings.TrimSpace(a.PasteType))
	if paste == "" {
		paste = "PASTE_NORMAL"
	}
	if err := ws.OneOf("paste_type", paste, pasteTypes...); err != nil {
		return nil, err
	}
	ss, err := s.get(ctx, id, resolveFields)
	if err != nil {
		return nil, err
	}
	src, _, err := ss.resolve("source_range", a.SourceRange)
	if err != nil {
		return nil, err
	}
	dst, _, err := ss.resolve("range_name", a.RangeName)
	if err != nil {
		return nil, err
	}
	if dst.StartRowIndex == nil && dst.StartColumnIndex == nil {
		return nil, mcp.UserErr("range_name must name the cells to paste into (e.g. Sheet2!A1), not a whole sheet")
	}
	req := map[string]any{"copyPaste": map[string]any{"source": src, "destination": dst, "pasteType": paste, "pasteOrientation": "NORMAL"}}
	if _, err := s.batchUpdate(ctx, id, []any{req}); err != nil {
		return nil, err
	}
	titles := ss.titles()
	return map[string]any{"copied": true, "spreadsheet_id": id, "source_range": src.a1(titles), "destination": dst.a1(titles), "paste_type": paste}, nil
}

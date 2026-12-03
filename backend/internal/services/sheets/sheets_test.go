package sheets

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

// fixture is a spreadsheet as spreadsheets.get returns it (sheetId 0 is
// omitted, like Google does).
func fixture() map[string]any {
	return map[string]any{
		"spreadsheetId":  "S1",
		"spreadsheetUrl": "https://docs.google.com/spreadsheets/d/S1/edit",
		"properties":     map[string]any{"title": "Grades", "locale": "en_US", "timeZone": "America/New_York"},
		"sheets": []any{
			map[string]any{
				"properties": map[string]any{"title": "Sheet1", "sheetType": "GRID",
					"gridProperties": map[string]any{"rowCount": 1000, "columnCount": 26, "frozenRowCount": 1}},
				"conditionalFormats": []any{map[string]any{
					"ranges":      []any{map[string]any{"startRowIndex": 1, "endRowIndex": 50, "startColumnIndex": 2, "endColumnIndex": 3}},
					"booleanRule": map[string]any{"condition": map[string]any{"type": "NUMBER_LESS", "values": []any{map[string]any{"userEnteredValue": "60"}}}, "format": map[string]any{"backgroundColor": map[string]any{"red": 1}, "textFormat": map[string]any{"bold": true}}},
				}, map[string]any{
					"ranges":       []any{map[string]any{"startColumnIndex": 3, "endColumnIndex": 4}},
					"gradientRule": map[string]any{"minpoint": map[string]any{"type": "MIN", "color": map[string]any{"red": 1, "green": 1, "blue": 1}}, "maxpoint": map[string]any{"type": "MAX", "color": map[string]any{"green": 1}}},
				}},
				"tables": []any{map[string]any{"tableId": "T1", "name": "Roster",
					"range":            map[string]any{"startRowIndex": 0, "endRowIndex": 10, "startColumnIndex": 0, "endColumnIndex": 3},
					"columnProperties": []any{map[string]any{"columnName": "Name", "columnType": "TEXT"}, map[string]any{"columnIndex": 1, "columnName": "Score", "columnType": "DOUBLE"}}}},
				"charts": []any{map[string]any{"chartId": 11, "spec": map[string]any{"title": "Scores"}}},
			},
			map[string]any{"properties": map[string]any{"sheetId": 42, "title": "My Data", "index": 1,
				"gridProperties": map[string]any{"rowCount": 100, "columnCount": 10},
				"tabColorStyle":  map[string]any{"rgbColor": map[string]any{"red": 1, "green": 0.502}}}},
			map[string]any{"properties": map[string]any{"sheetId": 7, "title": "Archive", "index": 2, "hidden": true,
				"gridProperties": map[string]any{"rowCount": 5, "columnCount": 30}}},
		},
		"namedRanges": []any{map[string]any{"namedRangeId": "nr1", "name": "Scores",
			"range": map[string]any{"sheetId": 42, "startRowIndex": 1, "endRowIndex": 20, "startColumnIndex": 1, "endColumnIndex": 2}}},
	}
}

// sheetsEnv registers the service and a metadata handler; grid (includeGridData)
// reads are answered by grid when set.
type sheetsEnv struct {
	*wstest.Env
	t       *testing.T
	updates [][]map[string]any // batchUpdate request lists, in order
	replies func(reqs []map[string]any) []any
	grid    func(r *gapitest.Req) any
	gets    []string              // fields of metadata reads
	meta    func() map[string]any // metadata to answer instead of fixture()
}

// collidingFixture adds a named range called Archive (on 'My Data'!A1:B3)
// next to the tab Archive: a bare "Archive" means the named range to Google.
func collidingFixture() map[string]any {
	f := fixture()
	f["namedRanges"] = append(f["namedRanges"].([]any), map[string]any{"namedRangeId": "nr2", "name": "Archive",
		"range": map[string]any{"sheetId": 42, "startRowIndex": 0, "endRowIndex": 3, "startColumnIndex": 0, "endColumnIndex": 2}})
	return f
}

func newEnv(t *testing.T) *sheetsEnv {
	e := &sheetsEnv{Env: wstest.New(t), t: t}
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}", func(r *gapitest.Req) any {
		if r.Query.Get("includeGridData") == "true" {
			if e.grid == nil {
				t.Errorf("unexpected grid read %s", r)
				return map[string]any{}
			}
			return e.grid(r)
		}
		e.gets = append(e.gets, r.Query.Get("fields"))
		if e.meta != nil {
			return e.meta()
		}
		return fixture()
	})
	e.Fake.On("POST", gapi.Sheets, "/spreadsheets/{id}", func(r *gapitest.Req) any {
		if !strings.HasSuffix(r.Param("id"), ":batchUpdate") {
			t.Errorf("unexpected POST %s", r)
		}
		var body struct {
			Requests []map[string]any `json:"requests"`
		}
		if err := r.Decode(&body); err != nil {
			t.Fatal(err)
		}
		e.updates = append(e.updates, body.Requests)
		out := map[string]any{"spreadsheetId": "S1"}
		if e.replies != nil {
			out["replies"] = e.replies(body.Requests)
		}
		return out
	})
	e.Register(New(e.Deps))
	return e
}

// lastUpdate returns the single request of the last batchUpdate.
func (e *sheetsEnv) lastUpdate() map[string]any {
	e.t.Helper()
	if len(e.updates) == 0 {
		e.t.Fatal("no batchUpdate was sent")
	}
	return e.updates[len(e.updates)-1][0]
}

func js(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSpace(buf.String())
}

// dig walks nested maps and slices: dig(m, "a", 0, "b").
func dig(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			s, _ := v.([]any)
			if k >= len(s) {
				return nil
			}
			v = s[k]
		}
	}
	return v
}

func call(e *sheetsEnv, tool string, args map[string]any) map[string]any {
	e.t.Helper()
	var out map[string]any
	e.CallJSON(tool, args, &out)
	return out
}

func wantErr(t *testing.T, e *sheetsEnv, tool string, args map[string]any, substr string) {
	t.Helper()
	if msg := e.CallErr(tool, args); !strings.Contains(msg, substr) {
		t.Fatalf("%s error %q does not contain %q", tool, msg, substr)
	}
}

// ---------------------------------------------------------------------------

func TestRegistrationTiersAndReadOnly(t *testing.T) {
	env := wstest.New(t)
	env.Register(New(env.Deps))
	all := env.ToolNames()
	want := []string{"create_spreadsheet", "read_sheet_values", "modify_sheet_values", "list_spreadsheets", "get_spreadsheet_info",
		"format_sheet_range", "list_sheet_tables", "create_sheet", "manage_sheet_tab", "append_table_rows", "resize_sheet_dimensions",
		"move_sheet_rows", "manage_conditional_formatting", "manage_named_range", "list_spreadsheet_comments", "manage_spreadsheet_comment"}
	if strings.Join(all, ",") != strings.Join(want, ",") {
		t.Fatalf("tools: %v", all)
	}
	if !strings.Contains(env.Reg.Instructions(), "Google Sheets") {
		t.Fatal("instructions missing")
	}
	for _, tool := range env.Reg.Tools() {
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || schema["additionalProperties"] != false {
			t.Errorf("%s schema: %v %s", tool.Name, err, tool.InputSchema)
		}
		if tool.Description == "" || tool.Title == "" {
			t.Errorf("%s: missing description/title", tool.Name)
		}
	}

	env = wstest.New(t, wstest.Tier("core"))
	env.Register(New(env.Deps))
	if got := strings.Join(env.ToolNames(), ","); got != "create_spreadsheet,read_sheet_values,modify_sheet_values" {
		t.Fatalf("core: %s", got)
	}
	env = wstest.New(t, wstest.Tier("extended"))
	env.Register(New(env.Deps))
	if got := len(env.ToolNames()); got != 7 {
		t.Fatalf("extended: %v", env.ToolNames())
	}
	env = wstest.New(t, wstest.ReadOnly)
	env.Register(New(env.Deps))
	got := env.ToolNames()
	sort.Strings(got)
	if strings.Join(got, ",") != "get_spreadsheet_info,list_sheet_tables,list_spreadsheet_comments,list_spreadsheets,read_sheet_values" {
		t.Fatalf("read-only tools: %v", got)
	}
	if !env.Tool("read_sheet_values").Annotations.ReadOnlyHint {
		t.Fatal("read tool not annotated read-only")
	}
}

func TestCreateSpreadsheet(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("POST", gapi.Sheets, "/spreadsheets", func(r *gapitest.Req) any {
		b := r.BodyMap()
		if dig(b, "properties", "title") != "Budget" || dig(b, "sheets", 1, "properties", "title") != "Q2" ||
			!strings.Contains(r.Query.Get("fields"), "spreadsheetUrl") {
			t.Errorf("create %s %s", r, r.Body)
		}
		return map[string]any{"spreadsheetId": "N1", "spreadsheetUrl": "https://docs.google.com/spreadsheets/d/N1/edit",
			"properties": map[string]any{"title": "Budget", "locale": "en_US", "timeZone": "Etc/GMT"},
			"sheets":     []any{map[string]any{"properties": map[string]any{"title": "Q1"}}, map[string]any{"properties": map[string]any{"sheetId": 5, "title": "Q2"}}}}
	})
	e.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		return map[string]any{"id": r.Param("id"), "parents": []string{"root0"}}
	})
	moved := false
	e.Fake.On("PATCH", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		moved = r.Param("id") == "N1" && r.Query.Get("addParents") == "F9" && r.Query.Get("removeParents") == "root0"
		return map[string]any{"id": "N1"}
	})
	out := call(e, "create_spreadsheet", map[string]any{"title": "Budget", "sheet_names": "Q1, Q2", "folder_id": "https://drive.google.com/drive/folders/F9"})
	if !moved || out["spreadsheet_id"] != "N1" || out["folder_id"] != "F9" || js(out["sheets"]) != `[{"sheet_id":0,"title":"Q1"},{"sheet_id":5,"title":"Q2"}]` {
		t.Fatalf("out %v (moved %v)", out, moved)
	}

	wantErr(t, e, "create_spreadsheet", map[string]any{"title": "x", "sheet_names": []string{"A", "a"}}, "twice")
	wantErr(t, e, "create_spreadsheet", map[string]any{}, "title is required")
}

func TestCreateSpreadsheetFolderFailureKeepsResult(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("POST", gapi.Sheets, "/spreadsheets", func(r *gapitest.Req) any {
		return map[string]any{"spreadsheetId": "N2", "properties": map[string]any{"title": "x"}}
	})
	e.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		return gapitest.Error(404, "notFound", "File not found: F0.")
	})
	out := call(e, "create_spreadsheet", map[string]any{"title": "x", "folder_id": "F0"})
	if out["spreadsheet_id"] != "N2" || !strings.Contains(fmt.Sprint(out["folder_error"]), "File not found") {
		t.Fatalf("out %v", out)
	}
}

func TestListSpreadsheets(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("GET", gapi.Drive, "/files", func(r *gapitest.Req) any {
		q := r.Query
		if !strings.Contains(q.Get("q"), "mimeType = 'application/vnd.google-apps.spreadsheet'") || !strings.Contains(q.Get("q"), `name contains 'Ada\'s'`) ||
			q.Get("orderBy") != "modifiedTime desc" || q.Get("pageSize") != "10" || q.Get("corpora") != "allDrives" || q.Get("supportsAllDrives") != "true" {
			t.Errorf("list %s", r)
		}
		return map[string]any{"files": []any{map[string]any{"id": "S1", "name": "Grades", "modifiedTime": "2026-10-01T00:00:00Z",
			"webViewLink": "https://docs.google.com/spreadsheets/d/S1/edit", "owners": []any{map[string]any{"displayName": "Ada", "emailAddress": "ada@example.com"}}}},
			"nextPageToken": "p2"}
	})
	out := call(e, "list_spreadsheets", map[string]any{"query": "Ada's", "max_results": 10})
	if out["count"] != 1.0 || out["next_page_token"] != "p2" || dig(out, "spreadsheets", 0, "owner") != "Ada <ada@example.com>" ||
		dig(out, "spreadsheets", 0, "spreadsheet_id") != "S1" {
		t.Fatalf("out %v", out)
	}
	wantErr(t, e, "list_spreadsheets", map[string]any{"corpora": "drive"}, "drive_id")
}

func TestGetSpreadsheetInfo(t *testing.T) {
	e := newEnv(t)
	out := call(e, "get_spreadsheet_info", map[string]any{"spreadsheet_id": "https://docs.google.com/spreadsheets/d/S1/edit#gid=0"})
	if len(e.gets) != 1 || !strings.Contains(e.gets[0], "conditionalFormats") || !strings.Contains(e.gets[0], "namedRanges(") {
		t.Fatalf("fields %v", e.gets)
	}
	if out["title"] != "Grades" || out["time_zone"] != "America/New_York" {
		t.Fatalf("out %v", out)
	}
	s0 := dig(out, "sheets", 0).(map[string]any)
	if s0["sheet_id"] != 0.0 || s0["rows"] != 1000.0 || s0["frozen_rows"] != 1.0 || dig(s0, "tables", 0, "range") != "Sheet1!A1:C10" ||
		dig(s0, "charts", 0, "title") != "Scores" {
		t.Fatalf("sheet 0 %v", s0)
	}
	rules := js(s0["conditional_formats"])
	if !strings.Contains(rules, `[0] NUMBER_LESS \"60\" -> background #FF0000, bold on Sheet1!C2:C50`) || !strings.Contains(rules, `[1] color scale MIN #FFFFFF | MAX #00FF00 on Sheet1!D:D`) {
		t.Fatalf("rules %s", rules)
	}
	if dig(out, "sheets", 1, "tab_color") != "#FF8000" || dig(out, "sheets", 2, "hidden") != true {
		t.Fatalf("sheets %v", out["sheets"])
	}
	if js(out["named_ranges"]) != `[{"name":"Scores","named_range_id":"nr1","range":"'My Data'!B2:B20"}]` {
		t.Fatalf("named ranges %s", js(out["named_ranges"]))
	}
}

func TestReadSheetValues(t *testing.T) {
	e := newEnv(t)
	var gridQuery string
	e.grid = func(r *gapitest.Req) any {
		gridQuery = r.Query.Get("ranges") + " | " + r.Query.Get("fields")
		return map[string]any{"sheets": []any{map[string]any{"data": []any{map[string]any{"startRow": 0, "startColumn": 1, "rowData": []any{
			map[string]any{"values": []any{map[string]any{"note": "check this"}, map[string]any{"hyperlink": "https://a.example", "textFormatRuns": []any{
				map[string]any{"format": map[string]any{"link": map[string]any{"uri": "https://a.example"}}}, map[string]any{"format": map[string]any{"link": map[string]any{"uri": "https://b.example"}}}}}}},
			map[string]any{"values": []any{map[string]any{}, map[string]any{"effectiveValue": map[string]any{"errorValue": map[string]any{"type": "DIVIDE_BY_ZERO", "message": "Function DIVIDE parameter 2 cannot be zero."}}}}},
		}}}}}}
	}
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		if r.Param("range") != "'My Data'!B1:C1000" || r.Query.Get("majorDimension") != "ROWS" {
			t.Errorf("values %s", r)
		}
		if r.Query.Get("valueRenderOption") == "FORMULA" {
			return map[string]any{"range": "'My Data'!B1:C1000", "values": [][]any{{"Name", "=HYPERLINK(\"https://a.example\",\"x\")"}, {"Ada", "=1/0"}}}
		}
		return map[string]any{"range": "'My Data'!B1:C1000", "values": [][]any{{"Name", "x"}, {}, {"Ada\tLovelace", "#DIV/0!", ""}}}
	})
	res := e.CallJSON("read_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "'My Data'!B:C",
		"include_formulas": true, "include_notes": true, "include_hyperlinks": true}, nil)
	if len(res.Content) != 2 {
		t.Fatalf("content %v", res.Content)
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].Text), &meta); err != nil {
		t.Fatal(err)
	}
	text := res.Content[1].Text
	if text != "#\tB\tC\n1\tName\tx\n3\tAda\\tLovelace\t#DIV/0!" {
		t.Fatalf("text %q", text)
	}
	if meta["rows"] != 3.0 || meta["columns"] != 2.0 || !strings.Contains(fmt.Sprint(meta["note"]), "'My Data'!B1:C1000") ||
		!strings.Contains(fmt.Sprint(meta["format"]), `\t`) {
		t.Fatalf("meta %v", meta)
	}
	if js(meta["formulas"]) != `[{"cell":"C1","formula":"=HYPERLINK(\"https://a.example\",\"x\")"},{"cell":"C2","formula":"=1/0"}]` {
		t.Fatalf("formulas %s", js(meta["formulas"]))
	}
	if js(meta["notes"]) != `[{"cell":"B1","note":"check this"}]` ||
		js(meta["hyperlinks"]) != `[{"cell":"C1","url":"https://a.example"},{"cell":"C1","url":"https://b.example"}]` ||
		dig(meta, "cell_errors", 0, "type") != "DIVIDE_BY_ZERO" || dig(meta, "cell_errors", 0, "cell") != "C2" {
		t.Fatalf("details %v", meta)
	}
	if !strings.HasPrefix(gridQuery, "'My Data'!B1:C3 | ") || !strings.Contains(gridQuery, "note,hyperlink,textFormatRuns(format(link(uri))),effectiveValue(errorValue(type,message))") {
		t.Fatalf("grid query %q", gridQuery)
	}
	// The two value reads went in one parallel batch, then one grid read.
	if calls := e.Fake.Calls(); len(calls) != 2 {
		t.Fatalf("round trips %v", calls)
	}
}

func TestReadSheetValuesDefaultsPagingAndValidation(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		switch r.Param("range") {
		case "1:5":
			if r.Query.Get("valueRenderOption") != "UNFORMATTED_VALUE" || r.Query.Get("dateTimeRenderOption") != "FORMATTED_STRING" {
				t.Errorf("render %s", r)
			}
			return map[string]any{"range": "Sheet1!A1:Z5", "values": []any{[]any{"a", 1.5, true}, []any{"b", 1e21, nil, "z"}}}
		case "'My Data'!B2:B3": // the named range Scores, bounded to max_rows
			return map[string]any{"range": "'My Data'!B2:B3", "values": [][]any{{"1"}, {"2"}}}
		case "Sheet1!A1:B2":
			return map[string]any{"range": "Sheet1!A1:B2"}
		}
		t.Errorf("range %s", r)
		return nil
	})
	res := e.CallJSON("read_sheet_values", map[string]any{"spreadsheet_id": "S1", "max_rows": 5, "value_render_option": "UNFORMATTED_VALUE", "max_chars": 1000}, nil)
	if res.Content[1].Text != "#\tA\tB\tC\tD\n1\ta\t1.5\ttrue\n2\tb\t1e+21\t\tz" {
		t.Fatalf("text %q", res.Content[1].Text)
	}
	// A named range is looked up first, so the read itself is bounded.
	var meta map[string]any
	res = e.CallJSON("read_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "Scores", "max_rows": 2}, nil)
	_ = json.Unmarshal([]byte(res.Content[0].Text), &meta)
	if meta["rows"] != 2.0 || !strings.Contains(fmt.Sprint(meta["note"]), `"Scores" refers to 'My Data'!B2:B20`) ||
		!strings.Contains(fmt.Sprint(meta["note"]), "limited to 'My Data'!B2:B3") || res.Content[1].Text != "#\tB\n2\t1\n3\t2" {
		t.Fatalf("named range read %v %q", meta, res.Content[1].Text)
	}
	// Validation on empty cells reads the requested range.
	e.grid = func(r *gapitest.Req) any {
		if r.Query.Get("ranges") != "Sheet1!A1:B2" || !strings.Contains(r.Query.Get("fields"), "dataValidation") {
			t.Errorf("grid %s", r)
		}
		dv := map[string]any{"dataValidation": map[string]any{"condition": map[string]any{"type": "ONE_OF_LIST", "values": []any{map[string]any{"userEnteredValue": "Yes"}, map[string]any{"userEnteredValue": "No"}}}, "strict": true}}
		return map[string]any{"sheets": []any{map[string]any{"data": []any{map[string]any{"rowData": []any{
			map[string]any{"values": []any{map[string]any{}, dv}}, map[string]any{"values": []any{map[string]any{}, dv}}}}}}}}
	}
	res = e.CallJSON("read_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "Sheet1!A1:B2", "include_validation": true}, nil)
	meta = nil
	_ = json.Unmarshal([]byte(res.Content[0].Text), &meta)
	if js(meta["validation"]) != `[{"range":"B1:B2","rule":"ONE_OF_LIST \"Yes\", \"No\" (strict)"}]` || meta["empty"] != true || len(res.Content) != 1 {
		t.Fatalf("validation %v", meta)
	}
	wantErr(t, e, "read_sheet_values", map[string]any{"spreadsheet_id": "S1", "value_render_option": "RAW"}, "value_render_option")
	wantErr(t, e, "read_sheet_values", map[string]any{"spreadsheet_id": "a/b"}, "not a valid Google ID")
}

func TestReadSheetValuesPaging(t *testing.T) {
	e := newEnv(t)
	rows := make([][]any, 300)
	for i := range rows {
		rows[i] = []any{fmt.Sprintf("row %d %s", i+1, strings.Repeat("x", 20))}
	}
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		return map[string]any{"range": "Sheet1!A1:A1000", "values": rows}
	})
	var meta map[string]any
	res := e.CallJSON("read_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1:A1000", "max_chars": 1000}, nil)
	_ = json.Unmarshal([]byte(res.Content[0].Text), &meta)
	next, ok := meta["next_offset"].(float64)
	if !ok || meta["truncated"] != true || len([]rune(res.Content[1].Text)) != 1000 {
		t.Fatalf("page 1 %v", meta)
	}
	res = e.CallJSON("read_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1:A1000", "max_chars": 1000, "offset": int(next)}, nil)
	if !strings.Contains(res.Content[0].Text, `"offset":1000`) {
		t.Fatalf("page 2 %s", res.Content[0].Text)
	}
}

func TestModifySheetValuesWrite(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("PUT", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		if r.Param("range") != "'My Data'!A1" || r.Query.Get("valueInputOption") != "RAW" || r.Query.Get("includeValuesInResponse") != "true" {
			t.Errorf("update %s", r)
		}
		if !strings.Contains(r.Path, "%27My%20Data%27%21A1") {
			t.Errorf("range not escaped as one segment: %s", r.Path)
		}
		if string(r.Body) != `{"majorDimension":"ROWS","values":[["Name","Score"],["Ada",12345678901234567890,true,null]]}` {
			t.Errorf("body %s", r.Body)
		}
		return map[string]any{"updatedRange": "'My Data'!A1:D2", "updatedRows": 2, "updatedColumns": 4, "updatedCells": 7,
			"updatedData": map[string]any{"range": "'My Data'!A1:D2", "values": [][]any{{"Name", "Score"}, {"Ada", "1.23E+19", "TRUE"}}}}
	})
	out := call(e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "'My Data'!A1", "value_input_option": "RAW",
		"values": `[["Name","Score"],["Ada",12345678901234567890,true,null]]`})
	if out["updated"] != true || out["updated_cells"] != 7.0 || out["updated_range"] != "'My Data'!A1:D2" || out["warning"] != nil {
		t.Fatalf("out %v", out)
	}

	// Error results are explained.
	e2 := newEnv(t)
	e2.Fake.On("PUT", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		if r.Query.Get("valueInputOption") != "USER_ENTERED" {
			t.Errorf("default input option %s", r)
		}
		return map[string]any{"updatedRange": "Sheet1!B2:B3", "updatedCells": 2,
			"updatedData": map[string]any{"range": "Sheet1!B2:B3", "values": [][]any{{"1"}, {"#REF!"}}}}
	})
	e2.grid = func(r *gapitest.Req) any {
		if r.Query.Get("ranges") != "Sheet1!B2:B3" {
			t.Errorf("error read %s", r)
		}
		return map[string]any{"sheets": []any{map[string]any{"data": []any{map[string]any{"startRow": 1, "startColumn": 1, "rowData": []any{
			map[string]any{}, map[string]any{"values": []any{map[string]any{"effectiveValue": map[string]any{"errorValue": map[string]any{"type": "REF", "message": "Reference does not exist."}}}}}}}}}}}
	}
	out = call(e2, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "B2", "values": [][]any{{"1"}, {"=Z0"}}})
	if out["warning"] == nil || js(out["cell_errors"]) != `[{"cell":"B3","message":"Reference does not exist.","type":"REF"}]` {
		t.Fatalf("errors %v", out)
	}

	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1"}, "exactly one of")
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1", "values": [][]any{{"a"}}, "clear_values": true}, "exactly one of")
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1", "values": []any{"a", "b"}}, "row 0 must be an array")
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1", "values": [][]any{{map[string]any{"x": 1}}}}, "values[0][0]")
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1", "values": "not json"}, "not valid JSON")
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1", "clear_values": true, "append": true}, "append needs values")
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1", "values": [][]any{{"a"}}, "value_input_option": "PARSED"}, "value_input_option")
}

func TestModifySheetValuesAppendClearCopy(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("POST", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		switch {
		case strings.HasSuffix(r.Path, "Sheet1%21A1%3AC1:append"):
			if r.Param("range") != "Sheet1!A1:C1:append" || r.Query.Get("insertDataOption") != "INSERT_ROWS" {
				t.Errorf("append %s", r)
			}
			return map[string]any{"tableRange": "Sheet1!A1:C10", "updates": map[string]any{"updatedRange": "Sheet1!A11:C11", "updatedRows": 1, "updatedColumns": 3, "updatedCells": 3}}
		case strings.HasSuffix(r.Path, ":clear"):
			return map[string]any{"clearedRange": "Sheet1!A2:C9"}
		}
		t.Errorf("unexpected %s", r)
		return nil
	})
	out := call(e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "Sheet1!A1:C1", "append": true, "values": [][]any{{"a", "b", "c"}}})
	if out["appended"] != true || out["table_range"] != "Sheet1!A1:C10" || out["updated_range"] != "Sheet1!A11:C11" {
		t.Fatalf("append %v", out)
	}
	out = call(e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "Sheet1!A2:C9", "clear_values": true})
	if out["cleared_range"] != "Sheet1!A2:C9" {
		t.Fatalf("clear %v", out)
	}
	out = call(e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "'My Data'!A30", "source_range": "Scores", "paste_type": "paste_values"})
	cp := e.lastUpdate()["copyPaste"]
	if js(dig(cp, "source")) != `{"endColumnIndex":2,"endRowIndex":20,"sheetId":42,"startColumnIndex":1,"startRowIndex":1}` ||
		js(dig(cp, "destination")) != `{"endColumnIndex":1,"endRowIndex":30,"sheetId":42,"startColumnIndex":0,"startRowIndex":29}` ||
		dig(cp, "pasteType") != "PASTE_VALUES" || out["source_range"] != "'My Data'!B2:B20" {
		t.Fatalf("copyPaste %s %v", js(cp), out)
	}
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "'My Data'", "source_range": "A1:B2"}, "not a whole sheet")
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "Nope!A1", "source_range": "A1:B2"}, `sheet "Nope" not found`)
}

func TestModifySheetValuesChips(t *testing.T) {
	e := newEnv(t)
	out := call(e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "Sheet1!F3:F5",
		"chips": []any{"https://drive.google.com/drive/folders/abc", "ada@example.com", []any{"1234567890abcdefghijKLMN", map[string]any{"type": "person", "email": "bo@example.com"}}}})
	if len(e.updates) != 1 || out["chips"] != 4.0 || out["cells"] != 3.0 || out["range"] != "Sheet1!F3:F5" {
		t.Fatalf("chips %v %s", out, js(e.updates))
	}
	u := e.updates[0]
	if js(dig(u[0], "updateCells", "range")) != `{"endColumnIndex":6,"endRowIndex":3,"sheetId":0,"startColumnIndex":5,"startRowIndex":2}` ||
		dig(u[0], "updateCells", "fields") != "userEnteredValue,chipRuns" ||
		dig(u[0], "updateCells", "rows", 0, "values", 0, "chipRuns", 0, "chip", "richLinkProperties", "uri") != "https://drive.google.com/drive/folders/abc" ||
		dig(u[1], "updateCells", "rows", 0, "values", 0, "chipRuns", 0, "chip", "personProperties", "email") != "ada@example.com" {
		t.Fatalf("updates %s", js(u))
	}
	multi := dig(u[2], "updateCells", "rows", 0, "values", 0)
	if dig(multi, "userEnteredValue", "stringValue") != "@ @" || dig(multi, "chipRuns", 1, "startIndex") != 2.0 ||
		dig(multi, "chipRuns", 0, "chip", "richLinkProperties", "uri") != "https://drive.google.com/open?id=1234567890abcdefghijKLMN" {
		t.Fatalf("multi-chip cell %s", js(multi))
	}

	// 10 Drive chips across 10 cells go in two batchUpdates (max 8 chips each) in one round trip.
	e.Fake.Reset()
	e.updates = nil
	var ten []any
	for i := 0; i < 10; i++ {
		ten = append(ten, fmt.Sprintf("https://drive.google.com/file/d/f%d/view", i))
	}
	out = call(e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1:J1", "chips": ten})
	if len(e.updates) != 2 || len(e.updates[0]) != 8 || len(e.updates[1]) != 2 || out["cells"] != 10.0 {
		t.Fatalf("batches %d %v", len(e.updates), out)
	}
	if calls := e.Fake.Calls(); len(calls) != 2 { // metadata + one batch of two batchUpdates
		t.Fatalf("round trips %v", calls)
	}
	// A JSON-encoded string and a plain email both work; one cell holds every chip.
	call(e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "B2", "chips": `[["a@x.com","b@x.com"]]`})
	if dig(e.lastUpdate(), "updateCells", "rows", 0, "values", 0, "userEnteredValue", "stringValue") != "@ @" {
		t.Fatalf("one-cell chips %s", js(e.lastUpdate()))
	}
	call(e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "B2", "chips": "ada@example.com"})
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "B2", "chips": "hello"}, "cannot tell what chip")
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "A1:B1", "chips": []any{"a@x.com", "b@x.com", "c@x.com"}}, "do not fit")
	wantErr(t, e, "modify_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "B2", "chips": "a@x.com", "chip_type": "file"}, "chip_type")
}

func TestPlaceChipsGrid(t *testing.T) {
	cells, err := placeChips([]any{[]any{"a@x.com", "b@x.com"}, []any{"c@x.com"}}, 0, 0, 1, 1, "")
	if err != nil || len(cells) != 3 || cells[2].row != 1 || cells[2].col != 0 {
		t.Fatalf("2D %v %v", cells, err)
	}
	cells, err = placeChips("a@x.com", 0, 0, 1, 1, "")
	if err != nil || len(cells) != 4 {
		t.Fatalf("fill %v %v", cells, err)
	}
	cells, err = placeChips([]any{"a@x.com", "b@x.com", "c@x.com"}, 0, 0, 1, 1, "")
	if err != nil || len(cells) != 3 || cells[2].row != 1 || cells[2].col != 0 {
		t.Fatalf("row-major %v %v", cells, err)
	}
	cells, err = placeChips([]any{"abc", "def"}, 2, 0, 2, -1, "drive")
	if err != nil || len(cells) != 2 || cells[1].row != 1 || cells[1].col != 2 {
		t.Fatalf("open column %v %v", cells, err)
	}
	if _, err := placeChips([]any{[]any{"a@x.com"}, []any{"b@x.com"}, []any{"c@x.com"}}, 0, 0, 1, 1, ""); err == nil {
		t.Fatal("too many rows accepted")
	}
}

func TestFormatSheetRange(t *testing.T) {
	e := newEnv(t)
	out := call(e, "format_sheet_range", map[string]any{"spreadsheet_id": "S1", "range_name": "'My Data'!A1:D1",
		"background_color": "#FFEECC", "text_color": "000000", "bold": true, "font_size": 12, "number_format_type": "currency",
		"number_format_pattern": "$#,##0", "horizontal_alignment": "center", "wrap_strategy": "WRAP", "merge_cells": true,
		"borders": "outer, inner_horizontal", "border_style": "dashed", "border_color": "#FF0000", "dropdown_values": []string{"open", " done ", ""}, "dropdown_strict": false})
	reqs := e.updates[0]
	if len(reqs) != 4 {
		t.Fatalf("requests %s", js(reqs))
	}
	rc := reqs[0]["repeatCell"]
	// Colors are written as *ColorStyle (which override the deprecated
	// backgroundColor/foregroundColor), with matching field masks.
	if dig(rc, "fields") != "userEnteredFormat.backgroundColorStyle,userEnteredFormat.textFormat.foregroundColorStyle,userEnteredFormat.textFormat.bold,userEnteredFormat.textFormat.fontSize,userEnteredFormat.numberFormat,userEnteredFormat.wrapStrategy,userEnteredFormat.horizontalAlignment" {
		t.Fatalf("fields %v", dig(rc, "fields"))
	}
	if js(dig(rc, "range")) != `{"endColumnIndex":4,"endRowIndex":1,"sheetId":42,"startColumnIndex":0,"startRowIndex":0}` ||
		js(dig(rc, "cell", "userEnteredFormat", "numberFormat")) != `{"pattern":"$#,##0","type":"CURRENCY"}` ||
		dig(rc, "cell", "userEnteredFormat", "backgroundColorStyle", "rgbColor", "green") != 0.9333 || dig(rc, "cell", "userEnteredFormat", "textFormat", "bold") != true ||
		js(dig(rc, "cell", "userEnteredFormat", "textFormat", "foregroundColorStyle")) != `{"rgbColor":{"blue":0,"green":0,"red":0}}` ||
		dig(rc, "cell", "userEnteredFormat", "backgroundColor") != nil || dig(rc, "cell", "userEnteredFormat", "textFormat", "foregroundColor") != nil {
		t.Fatalf("repeatCell %s", js(rc))
	}
	if dig(reqs[1], "mergeCells", "mergeType") != "MERGE_ALL" {
		t.Fatalf("merge %s", js(reqs[1]))
	}
	ub := reqs[2]["updateBorders"].(map[string]any)
	if ub["innerVertical"] != nil || dig(ub, "innerHorizontal", "style") != "DASHED" || dig(ub, "top", "colorStyle", "rgbColor", "red") != 1.0 ||
		dig(ub, "top", "color") != nil || ub["range"] == nil {
		t.Fatalf("borders %s", js(ub))
	}
	dv := reqs[3]["setDataValidation"]
	if js(dig(dv, "rule")) != `{"condition":{"type":"ONE_OF_LIST","values":[{"userEnteredValue":"open"},{"userEnteredValue":"done"}]},"showCustomUi":true,"strict":false}` {
		t.Fatalf("validation %s", js(dv))
	}
	if out["range"] != "'My Data'!A1:D1" || len(out["applied"].([]any)) != 10 {
		t.Fatalf("out %v", out)
	}

	call(e, "format_sheet_range", map[string]any{"spreadsheet_id": "S1", "range_name": "Scores", "merge_cells": false, "borders": "none", "clear_dropdown": true})
	reqs = e.updates[1]
	if reqs[0]["unmergeCells"] == nil || dig(reqs[1], "updateBorders", "left", "style") != "NONE" || js(reqs[2]["setDataValidation"]) != `{"range":{"endColumnIndex":2,"endRowIndex":20,"sheetId":42,"startColumnIndex":1,"startRowIndex":1}}` {
		t.Fatalf("unmerge/clear %s", js(reqs))
	}

	n := len(e.updates)
	for _, c := range []struct {
		args map[string]any
		msg  string
	}{
		{map[string]any{}, "at least one formatting option"},
		{map[string]any{"background_color": "blue"}, "not a hex color"},
		{map[string]any{"border_style": "SOLID"}, "need borders"},
		{map[string]any{"borders": "diagonal"}, "unknown border side"},
		{map[string]any{"borders": "none", "border_color": "#000000"}, "leave out"},
		{map[string]any{"merge_type": "MERGE_ROWS", "merge_cells": false}, "merge_type cannot"},
		{map[string]any{"dropdown_strict": true}, "dropdown_strict needs"},
		{map[string]any{"dropdown_values": []string{"a"}, "clear_dropdown": true}, "not both"},
		{map[string]any{"number_format_pattern": "0.0"}, "needs number_format_type"},
		{map[string]any{"wrap_strategy": "SHRINK"}, "wrap_strategy must be one of"},
	} {
		c.args["spreadsheet_id"], c.args["range_name"] = "S1", "A1:B2"
		wantErr(t, e, "format_sheet_range", c.args, c.msg)
	}
	wantErr(t, e, "format_sheet_range", map[string]any{"spreadsheet_id": "S1", "range_name": "B2", "merge_cells": true}, "at least 2 cells")
	wantErr(t, e, "format_sheet_range", map[string]any{"spreadsheet_id": "S1", "range_name": "A1:A9", "merge_type": "MERGE_ROWS"}, "at least 2 cells")
	wantErr(t, e, "format_sheet_range", map[string]any{"spreadsheet_id": "S1", "range_name": "NoSuchName", "bold": true}, "not A1 notation")
	if len(e.updates) != n {
		t.Fatal("a rejected call sent a batchUpdate")
	}
}

func TestTables(t *testing.T) {
	e := newEnv(t)
	out := call(e, "list_sheet_tables", map[string]any{"spreadsheet_id": "S1"})
	if out["count"] != 1.0 || dig(out, "tables", 0, "range") != "Sheet1!A1:C10" || dig(out, "tables", 0, "columns", 1, "name") != "Score" ||
		!strings.Contains(e.gets[0], "tables(tableId,name,range,columnProperties") {
		t.Fatalf("tables %v", out)
	}
	out = call(e, "append_table_rows", map[string]any{"spreadsheet_id": "S1", "table_id": "roster", "values": [][]any{{"Ada", 95, true, "=B2*2", nil}}})
	ac := e.lastUpdate()["appendCells"]
	if dig(ac, "tableId") != "T1" || dig(ac, "sheetId") != 0.0 || dig(ac, "fields") != "userEnteredValue" ||
		js(dig(ac, "rows", 0, "values")) != `[{"userEnteredValue":{"stringValue":"Ada"}},{"userEnteredValue":{"numberValue":95}},{"userEnteredValue":{"boolValue":true}},{"userEnteredValue":{"formulaValue":"=B2*2"}},{}]` {
		t.Fatalf("appendCells %s", js(ac))
	}
	if out["rows"] != 1.0 || out["table"] != "Roster" {
		t.Fatalf("out %v", out)
	}
	wantErr(t, e, "append_table_rows", map[string]any{"spreadsheet_id": "S1", "table_id": "T9", "values": [][]any{{"a"}}}, "list_sheet_tables")
	wantErr(t, e, "append_table_rows", map[string]any{"spreadsheet_id": "S1", "table_id": "T1", "values": [][]any{}}, "values is empty")
}

func TestCreateSheet(t *testing.T) {
	e := newEnv(t)
	e.replies = func(reqs []map[string]any) []any {
		if reqs[0]["addSheet"] != nil {
			return []any{map[string]any{"addSheet": map[string]any{"properties": map[string]any{"sheetId": 99, "title": "New", "index": 1}}}}
		}
		if reqs[0]["duplicateSheet"] != nil {
			return []any{map[string]any{"duplicateSheet": map[string]any{"properties": map[string]any{"sheetId": 100, "title": "Copy of My Data", "index": 3}}}}
		}
		return []any{map[string]any{}}
	}
	out := call(e, "create_sheet", map[string]any{"spreadsheet_id": "S1", "sheet_name": "New", "insert_sheet_index": 1, "row_count": 50})
	if js(e.lastUpdate()) != `{"addSheet":{"properties":{"gridProperties":{"rowCount":50},"index":1,"title":"New"}}}` || out["sheet_id"] != 99.0 {
		t.Fatalf("add %s %v", js(e.lastUpdate()), out)
	}
	out = call(e, "create_sheet", map[string]any{"spreadsheet_id": "S1", "source_sheet_name": "my data"})
	if js(e.lastUpdate()) != `{"duplicateSheet":{"sourceSheetId":42}}` || out["title"] != "Copy of My Data" || out["source_sheet"] != "My Data" {
		t.Fatalf("duplicate %s %v", js(e.lastUpdate()), out)
	}
	e.Fake.On("POST", gapi.Sheets, "/spreadsheets/{id}/sheets/{sheet}", func(r *gapitest.Req) any {
		if r.Param("id") != "S1" || r.Param("sheet") != "42:copyTo" || r.BodyMap()["destinationSpreadsheetId"] != "D2" {
			t.Errorf("copyTo %s %s", r, r.Body)
		}
		return map[string]any{"sheetId": 5, "title": "Copy of My Data", "index": 4}
	})
	out = call(e, "create_sheet", map[string]any{"spreadsheet_id": "S1", "source_sheet_name": "My Data", "destination_spreadsheet_id": "D2", "sheet_name": "Imported"})
	last := e.Fake.Last()
	if last.Path != "/spreadsheets/D2:batchUpdate" || js(e.lastUpdate()) != `{"updateSheetProperties":{"fields":"title","properties":{"sheetId":5,"title":"Imported"}}}` ||
		out["title"] != "Imported" || out["spreadsheet_id"] != "D2" {
		t.Fatalf("copyTo %s %s %v", last, js(e.lastUpdate()), out)
	}
	wantErr(t, e, "create_sheet", map[string]any{"spreadsheet_id": "S1", "destination_spreadsheet_id": "D2"}, "needs source_sheet_name")
	wantErr(t, e, "create_sheet", map[string]any{"spreadsheet_id": "S1", "source_sheet_name": "Nope"}, `"Sheet1", "My Data", "Archive"`)
	wantErr(t, e, "create_sheet", map[string]any{"spreadsheet_id": "S1", "source_sheet_name": "Sheet1", "row_count": 5}, "only for a new empty tab")
}

func TestManageSheetTab(t *testing.T) {
	e := newEnv(t)
	e.replies = func(reqs []map[string]any) []any {
		if reqs[0]["duplicateSheet"] != nil {
			return []any{map[string]any{"duplicateSheet": map[string]any{"properties": map[string]any{"sheetId": 77, "title": "Copy", "index": 1}}}}
		}
		return []any{map[string]any{}}
	}
	cases := []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"sheet_name": "Sheet1", "action": "rename", "new_name": " Totals "}, `{"updateSheetProperties":{"fields":"title","properties":{"sheetId":0,"title":"Totals"}}}`},
		{map[string]any{"sheet_name": "Sheet1", "action": "reorder", "new_index": 2}, `{"updateSheetProperties":{"fields":"index","properties":{"index":3,"sheetId":0}}}`},
		{map[string]any{"sheet_name": "Archive", "action": "reorder", "new_index": 0}, `{"updateSheetProperties":{"fields":"index","properties":{"index":0,"sheetId":7}}}`},
		{map[string]any{"sheet_name": "Archive", "action": "unhide"}, `{"updateSheetProperties":{"fields":"hidden","properties":{"hidden":false,"sheetId":7}}}`},
		{map[string]any{"sheet_name": "My Data", "action": "style", "tab_color": "#00FF00", "show_gridlines": false},
			`{"updateSheetProperties":{"fields":"tabColorStyle,gridProperties.hideGridlines","properties":{"gridProperties":{"hideGridlines":true},"sheetId":42,"tabColorStyle":{"rgbColor":{"blue":0,"green":1,"red":0}}}}}`},
		{map[string]any{"sheet_name": "My Data", "action": "style", "tab_color": "none"}, `{"updateSheetProperties":{"fields":"tabColorStyle","properties":{"sheetId":42,"tabColorStyle":{}}}}`},
		{map[string]any{"sheet_name": "My Data", "action": "delete"}, `{"deleteSheet":{"sheetId":42}}`},
		{map[string]any{"sheet_name": "Sheet1", "action": "duplicate", "new_name": "Copy", "new_index": 1}, `{"duplicateSheet":{"insertSheetIndex":1,"newSheetName":"Copy","sourceSheetId":0}}`},
	}
	for _, c := range cases {
		c.args["spreadsheet_id"] = "S1"
		out := call(e, "manage_sheet_tab", c.args)
		if got := js(e.lastUpdate()); got != c.want {
			t.Errorf("%v: %s", c.args, got)
		}
		if out["ok"] != true {
			t.Errorf("out %v", out)
		}
		if c.args["action"] == "duplicate" && out["new_sheet_id"] != 77.0 {
			t.Errorf("duplicate out %v", out)
		}
	}
	wantErr(t, e, "manage_sheet_tab", map[string]any{"spreadsheet_id": "S1", "sheet_name": "Sheet1", "action": "rename"}, "new_name is required")
	wantErr(t, e, "manage_sheet_tab", map[string]any{"spreadsheet_id": "S1", "sheet_name": "Sheet1", "action": "reorder", "new_index": 3}, "less than the number of tabs")
	wantErr(t, e, "manage_sheet_tab", map[string]any{"spreadsheet_id": "S1", "sheet_name": "Sheet1", "action": "hide", "tab_color": "#000000"}, "only apply to action=style")
	wantErr(t, e, "manage_sheet_tab", map[string]any{"spreadsheet_id": "S1", "sheet_name": "Sheet1", "action": "style"}, "style needs")
	wantErr(t, e, "manage_sheet_tab", map[string]any{"spreadsheet_id": "S1", "sheet_name": "Sheet1", "action": "archive"}, "action must be one of")
}

func TestManageSheetTabGuards(t *testing.T) {
	e := wstest.New(t)
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}", func(r *gapitest.Req) any {
		return map[string]any{"sheets": []any{
			map[string]any{"properties": map[string]any{"title": "Only"}},
			map[string]any{"properties": map[string]any{"sheetId": 3, "title": "Hidden", "hidden": true}},
		}}
	})
	e.Register(New(e.Deps))
	if msg := e.CallErr("manage_sheet_tab", map[string]any{"spreadsheet_id": "S", "sheet_name": "Only", "action": "hide"}); !strings.Contains(msg, "only visible tab") {
		t.Fatal(msg)
	}
	e2 := wstest.New(t)
	e2.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}", func(r *gapitest.Req) any {
		return map[string]any{"sheets": []any{map[string]any{"properties": map[string]any{"title": "Only"}}}}
	})
	e2.Register(New(e2.Deps))
	if msg := e2.CallErr("manage_sheet_tab", map[string]any{"spreadsheet_id": "S", "sheet_name": "Only", "action": "delete"}); !strings.Contains(msg, "at least one tab") {
		t.Fatal(msg)
	}
}

func TestResizeSheetDimensions(t *testing.T) {
	e := newEnv(t)
	out := call(e, "resize_sheet_dimensions", map[string]any{"spreadsheet_id": "S1", "sheet_name": "My Data",
		"column_sizes": map[string]any{"C": 120, "A": "200"}, "row_sizes": `{"1": 40}`, "auto_resize_columns": "D,E", "auto_resize_rows": []int{3},
		"frozen_row_count": 1, "frozen_column_count": 0, "hide_columns": []string{"G:H"}, "unhide_rows": "[4, 5]",
		"delete_rows": []any{2, "3", 9}, "delete_columns": []string{"B"}, "insert_rows": 2, "insert_rows_at": 8, "insert_columns": 1, "insert_columns_at": "D"})
	var kinds []string
	for _, r := range e.updates[0] {
		for k := range r {
			kinds = append(kinds, k)
		}
	}
	// The unchanged column freeze goes before the deletes, the growing row
	// freeze after the inserts.
	if strings.Join(kinds, ",") != "updateDimensionProperties,updateDimensionProperties,updateDimensionProperties,autoResizeDimensions,autoResizeDimensions,"+
		"updateSheetProperties,updateDimensionProperties,updateDimensionProperties,deleteDimension,deleteDimension,deleteDimension,insertDimension,insertDimension,updateSheetProperties" {
		t.Fatalf("kinds %v", kinds)
	}
	reqs := e.updates[0]
	if js(reqs[0]) != `{"updateDimensionProperties":{"fields":"pixelSize","properties":{"pixelSize":200},"range":{"dimension":"COLUMNS","endIndex":1,"sheetId":42,"startIndex":0}}}` {
		t.Fatalf("size %s", js(reqs[0]))
	}
	if js(dig(reqs[3], "autoResizeDimensions", "dimensions")) != `{"dimension":"COLUMNS","endIndex":5,"sheetId":42,"startIndex":3}` {
		t.Fatalf("auto %s", js(reqs[3]))
	}
	if js(reqs[5]) != `{"updateSheetProperties":{"fields":"gridProperties.frozenColumnCount","properties":{"gridProperties":{"frozenColumnCount":0},"sheetId":42}}}` ||
		js(reqs[13]) != `{"updateSheetProperties":{"fields":"gridProperties.frozenRowCount","properties":{"gridProperties":{"frozenRowCount":1},"sheetId":42}}}` {
		t.Fatalf("freeze %s %s", js(reqs[5]), js(reqs[13]))
	}
	if js(dig(reqs[6], "updateDimensionProperties", "range")) != `{"dimension":"COLUMNS","endIndex":8,"sheetId":42,"startIndex":6}` ||
		js(dig(reqs[7], "updateDimensionProperties", "range")) != `{"dimension":"ROWS","endIndex":5,"sheetId":42,"startIndex":3}` {
		t.Fatalf("hide %s %s", js(reqs[6]), js(reqs[7]))
	}
	// Deletes bottom-up: row 9, rows 2-3, column B.
	if js(dig(reqs[8], "deleteDimension", "range")) != `{"dimension":"ROWS","endIndex":9,"sheetId":42,"startIndex":8}` ||
		js(dig(reqs[9], "deleteDimension", "range")) != `{"dimension":"ROWS","endIndex":3,"sheetId":42,"startIndex":1}` ||
		js(dig(reqs[10], "deleteDimension", "range")) != `{"dimension":"COLUMNS","endIndex":2,"sheetId":42,"startIndex":1}` {
		t.Fatalf("deletes %s", js(reqs[8:11]))
	}
	// Insert before original row 8 (index 7) after 2 earlier rows were deleted -> index 5;
	// before original column D (index 3) after column B was deleted -> index 2.
	if js(reqs[11]) != `{"insertDimension":{"inheritFromBefore":true,"range":{"dimension":"ROWS","endIndex":7,"sheetId":42,"startIndex":5}}}` ||
		js(reqs[12]) != `{"insertDimension":{"inheritFromBefore":true,"range":{"dimension":"COLUMNS","endIndex":3,"sheetId":42,"startIndex":2}}}` {
		t.Fatalf("inserts %s %s", js(reqs[11]), js(reqs[12]))
	}
	if out["sheet"] != "My Data" || len(out["changes"].([]any)) != 13 {
		t.Fatalf("out %v", out)
	}

	call(e, "resize_sheet_dimensions", map[string]any{"spreadsheet_id": "S1", "insert_columns": 3, "delete_row_range": "5:10"})
	if js(e.updates[1]) != `[{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":10,"sheetId":0,"startIndex":4}}},{"appendDimension":{"dimension":"COLUMNS","length":3,"sheetId":0}}]` {
		t.Fatalf("second %s", js(e.updates[1]))
	}
	for _, c := range []struct {
		args map[string]any
		msg  string
	}{
		{map[string]any{}, "at least one change"},
		{map[string]any{"hide_columns": []string{"A1"}}, "not a column letter"},
		{map[string]any{"delete_rows": []int{0}}, "start at 1"},
		{map[string]any{"delete_rows": []int{3}, "delete_row_range": "4:5"}, "not both"},
		{map[string]any{"delete_row_range": "9:2"}, "start <= end"},
		{map[string]any{"column_sizes": map[string]any{"A": -5}}, "width in pixels"},
		{map[string]any{"insert_rows_at": 3}, "needs insert_rows"},
		{map[string]any{"hide_rows": "x"}, "row numbers"},
	} {
		c.args["spreadsheet_id"] = "S1"
		wantErr(t, e, "resize_sheet_dimensions", c.args, c.msg)
	}
}

func TestMoveSheetRows(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values:batchGet", func(r *gapitest.Req) any {
		if strings.Join(r.Query["ranges"], "|") != "Sheet1!5:6|'My Data'" || r.Query.Get("valueRenderOption") != "FORMULA" {
			t.Errorf("batchGet %s", r)
		}
		return map[string]any{"valueRanges": []any{
			map[string]any{"range": "Sheet1!A5:Z6", "values": [][]any{{"Ada", "95"}, {"Bo"}}},
			map[string]any{"range": "'My Data'!A1:J100", "values": make([][]any, 99)},
		}}
	})
	out := call(e, "move_sheet_rows", map[string]any{"spreadsheet_id": "S1", "source_sheet": "Sheet1", "start_row": 5, "end_row": 6, "destination_sheet": "My Data"})
	if calls := e.Fake.Calls(); len(calls) != 2 {
		t.Fatalf("round trips %v", calls)
	}
	// cutPaste (not copyPaste): references elsewhere to the moved cells follow
	// them, so deleting the emptied source rows leaves no #REF!.
	want := `[{"appendDimension":{"dimension":"ROWS","length":1,"sheetId":42}},` +
		`{"appendDimension":{"dimension":"COLUMNS","length":16,"sheetId":42}},` +
		`{"cutPaste":{"destination":{"columnIndex":0,"rowIndex":99,"sheetId":42},"pasteType":"PASTE_NORMAL","source":{"endColumnIndex":26,"endRowIndex":6,"sheetId":0,"startColumnIndex":0,"startRowIndex":4}}},` +
		`{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":6,"sheetId":0,"startIndex":4}}}]`
	if js(e.updates[0]) != want {
		t.Fatalf("requests %s", js(e.updates[0]))
	}
	if out["rows"] != 2.0 || out["to"] != "'My Data'!100:101" || out["from"] != "Sheet1!5:6" {
		t.Fatalf("out %v", out)
	}
	wantErr(t, e, "move_sheet_rows", map[string]any{"spreadsheet_id": "S1", "source_sheet": "Sheet1", "start_row": 5, "end_row": 4, "destination_sheet": "My Data"}, "end_row must be")
	wantErr(t, e, "move_sheet_rows", map[string]any{"spreadsheet_id": "S1", "source_sheet": "Sheet1", "start_row": 1, "end_row": 1, "destination_sheet": "sheet1"}, "different tabs")
}

func TestMoveSheetRowsEmptySource(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values:batchGet", func(r *gapitest.Req) any {
		return map[string]any{"valueRanges": []any{map[string]any{"range": "Sheet1!A5:Z6"}, map[string]any{"range": "'My Data'!A1:J100"}}}
	})
	wantErr(t, e, "move_sheet_rows", map[string]any{"spreadsheet_id": "S1", "source_sheet": "Sheet1", "start_row": 5, "end_row": 6, "destination_sheet": "My Data"}, "nothing to move")
	wantErr(t, e, "move_sheet_rows", map[string]any{"spreadsheet_id": "S1", "source_sheet": "Nope", "start_row": 5, "end_row": 6, "destination_sheet": "My Data"}, `sheet "Nope" not found`)
	if len(e.updates) != 0 {
		t.Fatal("batchUpdate sent")
	}
}

func TestManageConditionalFormatting(t *testing.T) {
	e := newEnv(t)
	out := call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "list"})
	if len(out["sheets"].([]any)) != 3 || !strings.Contains(js(dig(out, "sheets", 0, "rules")), "NUMBER_LESS") || len(e.updates) != 0 {
		t.Fatalf("list %v", out)
	}
	if !strings.Contains(e.gets[0], "conditionalFormats") {
		t.Fatalf("fields %v", e.gets)
	}

	out = call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "add", "range_name": "Sheet1!B2:B50",
		"condition_type": "date_before", "condition_values": "TODAY", "background_color": "#FF0000"})
	add := e.lastUpdate()["addConditionalFormatRule"]
	if js(add) != `{"index":2,"rule":{"booleanRule":{"condition":{"type":"DATE_BEFORE","values":[{"relativeDate":"TODAY"}]},"format":{"backgroundColor":{"blue":0,"green":0,"red":1}}},"ranges":[{"endColumnIndex":2,"endRowIndex":50,"sheetId":0,"startColumnIndex":1,"startRowIndex":1}]}}` {
		t.Fatalf("add %s", js(add))
	}
	if out["rule_index"] != 2.0 || len(out["rules"].([]any)) != 3 || !strings.Contains(fmt.Sprint(dig(out, "rules", 2)), "DATE_BEFORE TODAY -> background #FF0000 on Sheet1!B2:B50") {
		t.Fatalf("add out %v", out)
	}

	call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "add", "range_name": "'My Data'!C:C", "rule_index": 0,
		"gradient_points": `[{"type":"MIN","color":"#FFFFFF"},{"type":"PERCENTILE","value":50,"color":"#FFFF00"},{"type":"MAX","color":"#00FF00"}]`})
	add = e.lastUpdate()["addConditionalFormatRule"]
	if dig(add, "index") != 0.0 || dig(add, "rule", "gradientRule", "midpoint", "value") != "50" || dig(add, "rule", "ranges", 0, "sheetId") != 42.0 {
		t.Fatalf("gradient %s", js(add))
	}

	// Update keeps the existing condition values and bold, changes the color and type.
	out = call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "update", "rule_index": 0,
		"condition_type": "NUMBER_LESS_THAN_EQ", "background_color": "", "text_color": "#0000FF"})
	upd := e.lastUpdate()["updateConditionalFormatRule"]
	if js(upd) != `{"index":0,"rule":{"booleanRule":{"condition":{"type":"NUMBER_LESS_THAN_EQ","values":[{"userEnteredValue":"60"}]},"format":{"textFormat":{"bold":true,"foregroundColor":{"blue":1,"green":0,"red":0}}}},"ranges":[{"endColumnIndex":3,"endRowIndex":50,"sheetId":0,"startColumnIndex":2,"startRowIndex":1}]},"sheetId":0}` {
		t.Fatalf("update %s", js(upd))
	}
	if !strings.Contains(fmt.Sprint(dig(out, "rules", 0)), "text #0000FF, bold") {
		t.Fatalf("update out %v", out)
	}

	out = call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "delete", "rule_index": 1, "sheet_name": "Sheet1"})
	if js(e.lastUpdate()) != `{"deleteConditionalFormatRule":{"index":1,"sheetId":0}}` || len(out["rules"].([]any)) != 1 {
		t.Fatalf("delete %s %v", js(e.lastUpdate()), out)
	}

	for _, c := range []struct {
		args map[string]any
		msg  string
	}{
		{map[string]any{"action": "update"}, "rule_index is required"},
		{map[string]any{"action": "add", "condition_type": "BLANK", "background_color": "#000000"}, "range_name is required"},
		{map[string]any{"action": "add", "range_name": "A1:A9", "background_color": "#000000"}, "needs condition_type"},
		{map[string]any{"action": "add", "range_name": "A1:A9", "condition_type": "BLANK"}, "background_color and/or text_color"},
		{map[string]any{"action": "add", "range_name": "A1:A9", "condition_type": "NUMBER_BETWEEN", "condition_values": []int{1}, "text_color": "#000000"}, "takes 2 value(s)"},
		{map[string]any{"action": "add", "range_name": "A1:A9", "condition_type": "TEXT_IS_URL", "text_color": "#000000"}, "condition_type must be one of"},
		{map[string]any{"action": "add", "range_name": "A1:A9", "gradient_points": []any{map[string]any{"type": "MIN", "color": "#FFFFFF"}}}, "2 or 3"},
		{map[string]any{"action": "add", "range_name": "A1:A9", "gradient_points": []any{map[string]any{"type": "MIN", "color": "#FFFFFF"}, map[string]any{"type": "NUMBER", "color": "#000000"}}}, "needs a value"},
		{map[string]any{"action": "update", "rule_index": 1, "background_color": "#000000"}, "color scale"},
		{map[string]any{"action": "delete", "rule_index": 5}, "out of range"},
	} {
		c.args["spreadsheet_id"] = "S1"
		wantErr(t, e, "manage_conditional_formatting", c.args, c.msg)
	}
}

func TestManageNamedRange(t *testing.T) {
	e := newEnv(t)
	e.replies = func(reqs []map[string]any) []any {
		if reqs[0]["addNamedRange"] != nil {
			return []any{map[string]any{"addNamedRange": map[string]any{"namedRange": map[string]any{"namedRangeId": "nr9", "name": "Totals"}}}}
		}
		return []any{map[string]any{}}
	}
	out := call(e, "manage_named_range", map[string]any{"spreadsheet_id": "S1", "action": "list"})
	if out["count"] != 1.0 || dig(out, "named_ranges", 0, "range") != "'My Data'!B2:B20" {
		t.Fatalf("list %v", out)
	}
	out = call(e, "manage_named_range", map[string]any{"spreadsheet_id": "S1", "action": "create", "name": "Totals", "range_name": "'My Data'!D2:D9"})
	if js(e.lastUpdate()) != `{"addNamedRange":{"namedRange":{"name":"Totals","range":{"endColumnIndex":4,"endRowIndex":9,"sheetId":42,"startColumnIndex":3,"startRowIndex":1}}}}` ||
		out["named_range_id"] != "nr9" {
		t.Fatalf("create %s %v", js(e.lastUpdate()), out)
	}
	out = call(e, "manage_named_range", map[string]any{"spreadsheet_id": "S1", "action": "update", "name": "scores", "new_name": "AllScores", "new_range": "B2:B40"})
	if js(e.lastUpdate()) != `{"updateNamedRange":{"fields":"name,range","namedRange":{"name":"AllScores","namedRangeId":"nr1","range":{"endColumnIndex":2,"endRowIndex":40,"sheetId":0,"startColumnIndex":1,"startRowIndex":1}}}}` ||
		out["range"] != "Sheet1!B2:B40" {
		t.Fatalf("update %s %v", js(e.lastUpdate()), out)
	}
	e.gets = nil
	call(e, "manage_named_range", map[string]any{"spreadsheet_id": "S1", "action": "delete", "named_range_id": "nr1"})
	if js(e.lastUpdate()) != `{"deleteNamedRange":{"namedRangeId":"nr1"}}` || len(e.gets) != 0 {
		t.Fatalf("delete by id %s %v", js(e.lastUpdate()), e.gets)
	}
	out = call(e, "manage_named_range", map[string]any{"spreadsheet_id": "S1", "action": "delete", "name": "Scores"})
	if out["named_range_id"] != "nr1" || out["deleted"] != true {
		t.Fatalf("delete by name %v", out)
	}
	wantErr(t, e, "manage_named_range", map[string]any{"spreadsheet_id": "S1", "action": "create", "name": "X"}, "range_name is required")
	wantErr(t, e, "manage_named_range", map[string]any{"spreadsheet_id": "S1", "action": "update", "name": "Scores"}, "new_name and/or new_range")
	wantErr(t, e, "manage_named_range", map[string]any{"spreadsheet_id": "S1", "action": "delete"}, "named_range_id or name")
	wantErr(t, e, "manage_named_range", map[string]any{"spreadsheet_id": "S1", "action": "update", "name": "Nope", "new_name": "Y"}, "not found")
	wantErr(t, e, "manage_named_range", map[string]any{"spreadsheet_id": "S1", "action": "update", "name": "Scores", "new_name": "Scores"}, "nothing to change")
}

func TestSpreadsheetComments(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("GET", gapi.Drive, "/files/{id}/comments", func(r *gapitest.Req) any {
		if r.Param("id") != "S1" {
			t.Errorf("comments %s", r)
		}
		return map[string]any{"comments": []any{map[string]any{"id": "c1", "content": "Check B2", "author": map[string]any{"displayName": "Ada"}}}}
	})
	e.Fake.On("POST", gapi.Drive, "/files/{id}/comments", func(r *gapitest.Req) any {
		return map[string]any{"id": "c2", "content": r.BodyMap()["content"]}
	})
	out := call(e, "list_spreadsheet_comments", map[string]any{"spreadsheet_id": "https://docs.google.com/spreadsheets/d/S1/edit"})
	if out["count"] != 1.0 || dig(out, "comments", 0, "content") != "Check B2" {
		t.Fatalf("comments %v", out)
	}
	out = call(e, "manage_spreadsheet_comment", map[string]any{"spreadsheet_id": "S1", "action": "create", "content": "Done"})
	if out["created"] != true {
		t.Fatalf("create comment %v", out)
	}
}

func TestGoogleErrorIsShown(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		return gapitest.Error(400, "badRequest", "Unable to parse range: Nope!A1")
	})
	wantErr(t, e, "read_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "Nope!A1"}, "Google Sheets returned HTTP 400 (badRequest): Unable to parse range")

	e2 := wstest.New(t)
	e2.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}", func(r *gapitest.Req) any {
		return gapitest.Error(403, "SERVICE_DISABLED", "Google Sheets API has not been used in project 1 before or it is disabled.")
	})
	e2.Register(New(e2.Deps))
	if msg := e2.CallErr("get_spreadsheet_info", map[string]any{"spreadsheet_id": "S1"}); !strings.Contains(msg, `add "Google Sheets API" under Services`) {
		t.Fatal(msg)
	}
}

// ---------------------------------------------------------------------------
// Regression tests for review findings.

// A bare name means a named range before a tab (as in Google's A1 parsing);
// a quoted name is always the tab.
func TestBareNamePrefersNamedRange(t *testing.T) {
	var ss spreadsheet
	b, _ := json.Marshal(collidingFixture())
	if err := json.Unmarshal(b, &ss); err != nil {
		t.Fatal(err)
	}
	named := `{"sheetId":42,"startRowIndex":0,"endRowIndex":3,"startColumnIndex":0,"endColumnIndex":2}`
	for in, want := range map[string]string{
		"Archive": named, "archive": named, "'Archive'": `{"sheetId":7}`, "'archive'": `{"sheetId":7}`,
		"Archive!A1": `{"sheetId":7,"startRowIndex":0,"endRowIndex":1,"startColumnIndex":0,"endColumnIndex":1}`,
		"My Data":    `{"sheetId":42}`, "Scores": `{"sheetId":42,"startRowIndex":1,"endRowIndex":20,"startColumnIndex":1,"endColumnIndex":2}`,
	} {
		g, _, err := ss.resolve("range_name", in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got := gridJSON(t, g); got != want {
			t.Errorf("resolve(%q) = %s, want %s", in, got, want)
		}
	}

	e := newEnv(t)
	e.meta = collidingFixture
	out := call(e, "format_sheet_range", map[string]any{"spreadsheet_id": "S1", "range_name": "Archive", "bold": true})
	if js(dig(e.lastUpdate(), "repeatCell", "range")) != `{"endColumnIndex":2,"endRowIndex":3,"sheetId":42,"startColumnIndex":0,"startRowIndex":0}` ||
		out["range"] != "'My Data'!A1:B3" {
		t.Fatalf("bare Archive %s %v", js(e.lastUpdate()), out)
	}
	out = call(e, "format_sheet_range", map[string]any{"spreadsheet_id": "S1", "range_name": "'Archive'", "bold": true})
	if js(dig(e.lastUpdate(), "repeatCell", "range")) != `{"sheetId":7}` || out["range"] != "'Archive'" {
		t.Fatalf("quoted Archive %s %v", js(e.lastUpdate()), out)
	}

	// read_sheet_values reads the named range, bounded like an A1 range, for
	// both the values and the formulas.
	var reads []string
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		reads = append(reads, r.Param("range"))
		return map[string]any{"range": r.Param("range"), "values": [][]any{{"a", "=1"}, {"b"}}}
	})
	res := e.CallJSON("read_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "Archive", "max_rows": 2, "include_formulas": true}, nil)
	if strings.Join(reads, "|") != "'My Data'!A1:B2|'My Data'!A1:B2" || !strings.Contains(res.Content[0].Text, `refers to 'My Data'!A1:B3`) {
		t.Fatalf("reads %v %s", reads, res.Content[0].Text)
	}
	reads = nil
	e.CallJSON("read_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "'Archive'"}, nil)
	if strings.Join(reads, "|") != "Archive!1:1000" { // with a cell part the bare tab name is unambiguous
		t.Fatalf("quoted read %v", reads)
	}
}

func TestMoveSheetRowsQuotesDestination(t *testing.T) {
	e := newEnv(t)
	e.meta = collidingFixture
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values:batchGet", func(r *gapitest.Req) any {
		// Bare Archive would read the named range on 'My Data' instead of the tab.
		if strings.Join(r.Query["ranges"], "|") != "Sheet1!2:2|'Archive'" {
			t.Errorf("batchGet %s", r)
		}
		return map[string]any{"valueRanges": []any{
			map[string]any{"range": "Sheet1!A2:Z2", "values": [][]any{{"Ada"}}},
			map[string]any{"range": "Archive!A1:AD5", "values": [][]any{{"h"}, {"x"}, {"y"}}},
		}}
	})
	out := call(e, "move_sheet_rows", map[string]any{"spreadsheet_id": "S1", "source_sheet": "Sheet1", "start_row": 2, "end_row": 2, "destination_sheet": "Archive"})
	if js(dig(e.updates[0][0], "cutPaste", "destination")) != `{"columnIndex":0,"rowIndex":3,"sheetId":7}` || out["to"] != "Archive!4:4" {
		t.Fatalf("move %s %v", js(e.updates), out)
	}
}

func TestReadSheetValuesUnboundedNameKeepsWindow(t *testing.T) {
	e := newEnv(t)
	// A name the metadata does not know is sent as is; values, formulas and
	// cell details are all cut to the max_rows window.
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		if r.Param("range") != "Table1" {
			t.Errorf("range %s", r)
		}
		if r.Query.Get("valueRenderOption") == "FORMULA" {
			return map[string]any{"range": "Sheet1!A1:B5", "values": [][]any{{"=1"}, {"x"}, {"y"}, {"=4"}, {"=5"}}}
		}
		return map[string]any{"range": "Sheet1!A1:B5", "values": [][]any{{"1"}, {"x"}, {"y"}, {"4"}, {"5"}}}
	})
	e.grid = func(r *gapitest.Req) any {
		if r.Query.Get("ranges") != "Sheet1!A1:B2" {
			t.Errorf("details outside the window: %s", r)
		}
		return map[string]any{}
	}
	var meta map[string]any
	res := e.CallJSON("read_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "Table1", "max_rows": 2,
		"include_formulas": true, "include_validation": true}, nil)
	_ = json.Unmarshal([]byte(res.Content[0].Text), &meta)
	if js(meta["formulas"]) != `[{"cell":"A1","formula":"=1"}]` || meta["rows"] != 2.0 || meta["range"] != "Sheet1!A1:B2" ||
		!strings.Contains(fmt.Sprint(meta["note"]), "first 2 rows") {
		t.Fatalf("meta %v", meta)
	}
}

func TestReadSmartChipTypes(t *testing.T) {
	e := newEnv(t)
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		return map[string]any{"range": "Sheet1!A1", "values": [][]any{{"@"}}}
	})
	link := func(uri, mime string) map[string]any {
		p := map[string]any{"uri": uri}
		if mime != "" {
			p["mimeType"] = mime
		}
		return map[string]any{"chip": map[string]any{"richLinkProperties": p}}
	}
	e.grid = func(r *gapitest.Req) any {
		runs := []any{
			link("https://docs.google.com/document/d/D1/edit", "application/vnd.google-apps.document"),
			link("https://www.youtube.com/watch?v=abc", ""),
			link("https://calendar.google.com/calendar/event?eid=xyz", ""),
			link("https://maps.google.com/?q=Paris", ""),
			link("https://example.com/page", ""),
			map[string]any{"chip": map[string]any{"personProperties": map[string]any{"email": "ada@example.com"}}},
			map[string]any{"startIndex": 3}, // a plain-text run
		}
		return map[string]any{"sheets": []any{map[string]any{"data": []any{map[string]any{"rowData": []any{
			map[string]any{"values": []any{map[string]any{"chipRuns": runs}}}}}}}}}
	}
	var meta map[string]any
	res := e.CallJSON("read_sheet_values", map[string]any{"spreadsheet_id": "S1", "range_name": "Sheet1!A1", "include_smart_chips": true}, nil)
	_ = json.Unmarshal([]byte(res.Content[0].Text), &meta)
	var types []string
	for _, c := range meta["smart_chips"].([]any) {
		types = append(types, fmt.Sprint(dig(c, "type")))
	}
	if strings.Join(types, ",") != "drive,youtube,calendar_event,maps,rich_link,person" ||
		dig(meta, "smart_chips", 0, "mime_type") != "application/vnd.google-apps.document" {
		t.Fatalf("chips %s", js(meta["smart_chips"]))
	}
	for uri, want := range map[string]string{
		"https://drive.google.com/file/d/F/view": "drive", "https://youtu.be/abc": "youtube", "https://m.youtube.com/watch?v=1": "youtube",
		"https://www.google.com/maps/place/x": "maps", "https://maps.app.goo.gl/abc": "maps", "not a url": "rich_link", "https://notyoutube.com/": "rich_link",
	} {
		if got := richLinkType(uri); got != want {
			t.Errorf("richLinkType(%q) = %q, want %q", uri, got, want)
		}
	}
}

func TestConditionalFormattingDatesAndMergedValues(t *testing.T) {
	e := newEnv(t)
	cond := func() string {
		return js(dig(e.lastUpdate(), "addConditionalFormatRule", "rule", "booleanRule", "condition"))
	}
	// DATE_EQ takes no relative date in the API: written as a custom formula
	// relative to the range's first cell.
	out := call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "add", "range_name": "Sheet1!B2:B50",
		"condition_type": "DATE_EQ", "condition_values": []any{"today"}, "background_color": "#FF0000"})
	if cond() != `{"type":"CUSTOM_FORMULA","values":[{"userEnteredValue":"=AND(ISNUMBER(B2),INT(B2)=TODAY())"}]}` ||
		!strings.Contains(fmt.Sprint(out["note"]), "DATE_EQ does not take relative dates") {
		t.Fatalf("DATE_EQ TODAY %s %v", cond(), out["note"])
	}
	out = call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "add", "range_name": "Sheet1!B2:B50",
		"condition_type": "DATE_EQ", "condition_values": []any{"2026-05-01"}, "background_color": "#FF0000"})
	if cond() != `{"type":"DATE_EQ","values":[{"userEnteredValue":"2026-05-01"}]}` || out["note"] != nil {
		t.Fatalf("DATE_EQ exact %s", cond())
	}
	call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "add", "range_name": "Sheet1!B2:B50",
		"condition_type": "DATE_AFTER", "condition_values": []any{"past_week"}, "background_color": "#FF0000"})
	if cond() != `{"type":"DATE_AFTER","values":[{"relativeDate":"PAST_WEEK"}]}` {
		t.Fatalf("DATE_AFTER %s", cond())
	}
	// DATE_BETWEEN is a data-validation-only condition.
	call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "add", "range_name": "'My Data'!C3:C9",
		"condition_type": "DATE_BETWEEN", "condition_values": []any{"2026-01-01", "past_week"}, "text_color": "#0000FF"})
	if cond() != `{"type":"CUSTOM_FORMULA","values":[{"userEnteredValue":"=AND(ISNUMBER(C3),INT(C3)>=MIN(DATEVALUE(\"2026-01-01\"),TODAY()-7),INT(C3)<=MAX(DATEVALUE(\"2026-01-01\"),TODAY()-7))"}]}` {
		t.Fatalf("DATE_BETWEEN %s", cond())
	}

	// The merged condition is checked: one kept value cannot make a BETWEEN.
	n := len(e.updates)
	wantErr(t, e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "update", "rule_index": 0,
		"condition_type": "NUMBER_BETWEEN"}, "rule 0 has 1 value(s) but condition_type NUMBER_BETWEEN takes 2")
	if len(e.updates) != n {
		t.Fatal("an invalid rule was sent")
	}
	call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "update", "rule_index": 0,
		"condition_type": "NUMBER_BETWEEN", "condition_values": []any{1, 5}})
	if js(dig(e.lastUpdate(), "updateConditionalFormatRule", "rule", "booleanRule", "condition")) != `{"type":"NUMBER_BETWEEN","values":[{"userEnteredValue":"1"},{"userEnteredValue":"5"}]}` {
		t.Fatalf("between %s", js(e.lastUpdate()))
	}

	// A kept relative date: fine for DATE_EQ (as a formula), not for a number.
	e.meta = func() map[string]any {
		f := fixture()
		rule := dig(f, "sheets", 0, "conditionalFormats", 0).(map[string]any)
		rule["booleanRule"].(map[string]any)["condition"] = map[string]any{"type": "DATE_BEFORE", "values": []any{map[string]any{"relativeDate": "TODAY"}}}
		return f
	}
	wantErr(t, e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "update", "rule_index": 0,
		"condition_type": "NUMBER_GREATER"}, "relative date")
	call(e, "manage_conditional_formatting", map[string]any{"spreadsheet_id": "S1", "action": "update", "rule_index": 0, "condition_type": "DATE_EQ"})
	if js(dig(e.lastUpdate(), "updateConditionalFormatRule", "rule", "booleanRule", "condition")) != `{"type":"CUSTOM_FORMULA","values":[{"userEnteredValue":"=AND(ISNUMBER(C2),INT(C2)=TODAY())"}]}` {
		t.Fatalf("kept relative date %s", js(e.lastUpdate()))
	}
}

func TestResizeFreezeOrder(t *testing.T) {
	e := newEnv(t)
	// Archive has 5 rows: the rows are added first, then 8 are frozen.
	call(e, "resize_sheet_dimensions", map[string]any{"spreadsheet_id": "S1", "sheet_name": "Archive", "insert_rows": 10, "frozen_row_count": 8})
	if js(e.updates[0]) != `[{"appendDimension":{"dimension":"ROWS","length":10,"sheetId":7}},`+
		`{"updateSheetProperties":{"fields":"gridProperties.frozenRowCount","properties":{"gridProperties":{"frozenRowCount":8},"sheetId":7}}}]` {
		t.Fatalf("grow then freeze %s", js(e.updates[0]))
	}
	// Sheet1 has 1 frozen row: unfreezing goes before the delete.
	call(e, "resize_sheet_dimensions", map[string]any{"spreadsheet_id": "S1", "sheet_name": "Sheet1", "frozen_row_count": 0, "delete_rows": []int{5}})
	if js(e.updates[1]) != `[{"updateSheetProperties":{"fields":"gridProperties.frozenRowCount","properties":{"gridProperties":{"frozenRowCount":0},"sheetId":0}}},`+
		`{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":5,"sheetId":0,"startIndex":4}}}]` {
		t.Fatalf("unfreeze then delete %s", js(e.updates[1]))
	}
	n := len(e.updates)
	for _, c := range []struct {
		args map[string]any
		msg  string
	}{
		{map[string]any{"frozen_row_count": 5}, "would freeze all 5 rows"},
		{map[string]any{"delete_row_range": "2:5", "frozen_row_count": 1}, "would freeze all 1 rows"},
		{map[string]any{"frozen_column_count": 30}, "would freeze all 30 columns"},
	} {
		c.args["spreadsheet_id"], c.args["sheet_name"] = "S1", "Archive"
		wantErr(t, e, "resize_sheet_dimensions", c.args, c.msg)
	}
	if len(e.updates) != n {
		t.Fatal("an invalid resize was sent")
	}
}

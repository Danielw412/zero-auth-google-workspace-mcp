package sheets

import (
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
)

// Regression tests: a batch must never leave a tab without an unfrozen row
// or column at any step (Sheets refuses the whole batch), and row numbers
// past the grid are refused before anything is sent.

// smallFixture adds "Small": 4 rows (2 frozen) and 3 columns (1 frozen).
func smallFixture() map[string]any {
	f := fixture()
	f["sheets"] = append(f["sheets"].([]any), map[string]any{"properties": map[string]any{"sheetId": 9, "title": "Small", "index": 3,
		"gridProperties": map[string]any{"rowCount": 4, "columnCount": 3, "frozenRowCount": 2, "frozenColumnCount": 1}}})
	return f
}

func TestResizeKeepsAnUnfrozenRowAtEveryStep(t *testing.T) {
	e := newEnv(t)
	e.meta = smallFixture
	resize := func(args map[string]any) string {
		t.Helper()
		n := len(e.updates)
		args["spreadsheet_id"], args["sheet_name"] = "S1", "Small"
		call(e, "resize_sheet_dimensions", args)
		if len(e.updates) != n+1 {
			t.Fatal("no batchUpdate sent")
		}
		return js(e.updates[n])
	}
	// The review case: deleting rows 3-4 first would leave only the 2 frozen
	// rows. The append goes first; the freeze still comes last.
	got := resize(map[string]any{"delete_row_range": "3:4", "insert_rows": 3, "frozen_row_count": 3})
	if got != `[{"appendDimension":{"dimension":"ROWS","length":3,"sheetId":9}},`+
		`{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":4,"sheetId":9,"startIndex":2}}},`+
		`{"updateSheetProperties":{"fields":"gridProperties.frozenRowCount","properties":{"gridProperties":{"frozenRowCount":3},"sheetId":9}}}]` {
		t.Fatalf("append first %s", got)
	}
	// An insert below the frozen rows also goes first, and the deletes after
	// it shift: original row 3 stays index 2, original row 4 (index 3) is
	// now index 6.
	got = resize(map[string]any{"delete_rows": []int{3, 4}, "insert_rows": 3, "insert_rows_at": 4})
	if got != `[{"insertDimension":{"inheritFromBefore":true,"range":{"dimension":"ROWS","endIndex":6,"sheetId":9,"startIndex":3}}},`+
		`{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":7,"sheetId":9,"startIndex":6}}},`+
		`{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":3,"sheetId":9,"startIndex":2}}}]` {
		t.Fatalf("insert first, split delete %s", got)
	}
	// An insert at the frozen boundary may join the frozen rows: with a
	// requested freeze the freeze is lifted for the deletes and set at the end.
	got = resize(map[string]any{"delete_rows": []int{3, 4}, "insert_rows": 3, "insert_rows_at": 3, "frozen_row_count": 3})
	if got != `[{"updateSheetProperties":{"fields":"gridProperties.frozenRowCount","properties":{"gridProperties":{"frozenRowCount":0},"sheetId":9}}},`+
		`{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":4,"sheetId":9,"startIndex":2}}},`+
		`{"insertDimension":{"inheritFromBefore":true,"range":{"dimension":"ROWS","endIndex":5,"sheetId":9,"startIndex":2}}},`+
		`{"updateSheetProperties":{"fields":"gridProperties.frozenRowCount","properties":{"gridProperties":{"frozenRowCount":3},"sheetId":9}}}]` {
		t.Fatalf("lift the freeze %s", got)
	}
	// Deleting a frozen row shrinks the frozen area: a requested count is set
	// again after the delete.
	got = resize(map[string]any{"delete_rows": []int{1}, "frozen_row_count": 2})
	if got != `[{"updateSheetProperties":{"fields":"gridProperties.frozenRowCount","properties":{"gridProperties":{"frozenRowCount":2},"sheetId":9}}},`+
		`{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":1,"sheetId":9,"startIndex":0}}},`+
		`{"updateSheetProperties":{"fields":"gridProperties.frozenRowCount","properties":{"gridProperties":{"frozenRowCount":2},"sheetId":9}}}]` {
		t.Fatalf("refreeze %s", got)
	}
	// Columns: deleting B:C would leave only the frozen column A; appending one first keeps one.
	got = resize(map[string]any{"delete_columns": []string{"B:C"}, "insert_columns": 1})
	if got != `[{"appendDimension":{"dimension":"COLUMNS","length":1,"sheetId":9}},`+
		`{"deleteDimension":{"range":{"dimension":"COLUMNS","endIndex":3,"sheetId":9,"startIndex":1}}}]` {
		t.Fatalf("columns %s", got)
	}

	n := len(e.updates)
	for _, c := range []struct {
		args map[string]any
		msg  string
	}{
		{map[string]any{"delete_row_range": "3:4"}, `would leave "Small" with only its 2 frozen rows`},
		{map[string]any{"delete_rows": []int{3, 4}, "insert_rows": 1, "insert_rows_at": 3}, "only its 2 frozen rows"}, // boundary insert, no freeze given
		{map[string]any{"delete_columns": []string{"B", "C"}}, "only its 1 frozen columns"},
		{map[string]any{"delete_row_range": "1:4", "frozen_row_count": 0}, "cannot delete every row"},
		{map[string]any{"delete_rows": []int{5}}, `cannot delete row 5: "Small" has 4 rows (the last is 4)`},
		{map[string]any{"delete_row_range": "3:9"}, "cannot delete row 9"},
		{map[string]any{"delete_columns": []string{"D"}}, `cannot delete column D: "Small" has 3 columns (the last is C)`},
		{map[string]any{"delete_row_range": "3:4", "insert_rows": 2, "frozen_row_count": 4}, "would freeze all 4 rows"},
	} {
		c.args["spreadsheet_id"], c.args["sheet_name"] = "S1", "Small"
		wantErr(t, e, "resize_sheet_dimensions", c.args, c.msg)
	}
	if len(e.updates) != n {
		t.Fatal("an invalid resize was sent")
	}
}

func TestShiftSpans(t *testing.T) {
	got := shiftSpans([]span{{8, 10}, {3, 6}, {0, 1}}, 4, 2)
	want := []span{{10, 12}, {6, 8}, {3, 4}, {0, 1}}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%v", got)
		}
	}
}

func TestMoveSheetRowsGridChecks(t *testing.T) {
	e := newEnv(t)
	e.meta = smallFixture
	e.Fake.On("GET", gapi.Sheets, "/spreadsheets/{id}/values:batchGet", func(r *gapitest.Req) any {
		return map[string]any{"valueRanges": []any{
			map[string]any{"range": "Small!A3:C4", "values": [][]any{{"a"}, {"b"}}},
			map[string]any{"range": "'My Data'!A1:J100", "values": [][]any{{"h"}}},
		}}
	})
	move := func(start, end int) map[string]any {
		return map[string]any{"spreadsheet_id": "S1", "source_sheet": "Small", "start_row": start, "end_row": end, "destination_sheet": "My Data"}
	}
	wantErr(t, e, "move_sheet_rows", move(3, 7), `end_row 7 is past the last row of "Small" (4 rows); use end_row 4 or less`)
	wantErr(t, e, "move_sheet_rows", move(6, 7), `"Small" has only 4 rows`)
	if len(e.updates) != 0 {
		t.Fatal("batchUpdate sent")
	}
	// Rows 3-4 are all the unfrozen rows: row 4 is emptied but kept.
	out := call(e, "move_sheet_rows", move(3, 4))
	reqs := e.updates[0]
	if len(reqs) != 2 || reqs[0]["cutPaste"] == nil ||
		js(reqs[1]) != `{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":3,"sheetId":9,"startIndex":2}}}` {
		t.Fatalf("requests %s", js(reqs))
	}
	if note, _ := out["note"].(string); !strings.Contains(note, "now row 3") || out["rows"] != 2.0 {
		t.Fatalf("out %v", out)
	}
	// Moving the frozen rows with the others keeps the last row too.
	call(e, "move_sheet_rows", move(1, 4))
	if js(e.updates[1][len(e.updates[1])-1]) != `{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":3,"sheetId":9,"startIndex":0}}}` {
		t.Fatalf("requests %s", js(e.updates[1]))
	}
	// Leaving an unfrozen row (row 4) deletes all moved rows.
	call(e, "move_sheet_rows", move(2, 3))
	if last := e.updates[2][len(e.updates[2])-1]; js(last) != `{"deleteDimension":{"range":{"dimension":"ROWS","endIndex":3,"sheetId":9,"startIndex":1}}}` || len(e.updates[2]) != 2 {
		t.Fatalf("requests %s", js(e.updates[2]))
	}
	// With 3 rows (2 frozen), moving the only unfrozen row cuts it and deletes nothing.
	e.meta = func() map[string]any {
		f := smallFixture()
		sheets := f["sheets"].([]any)
		sheets[len(sheets)-1].(map[string]any)["properties"].(map[string]any)["gridProperties"].(map[string]any)["rowCount"] = 3
		return f
	}
	call(e, "move_sheet_rows", move(3, 3))
	if len(e.updates[3]) != 1 || e.updates[3][0]["cutPaste"] == nil {
		t.Fatalf("requests %s", js(e.updates[3]))
	}
}

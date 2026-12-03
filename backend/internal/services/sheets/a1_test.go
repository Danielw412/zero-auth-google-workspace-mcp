package sheets

import (
	"encoding/json"
	"testing"
)

func TestColumnLetters(t *testing.T) {
	for letters, want := range map[string]int{"A": 0, "b": 1, "Z": 25, "AA": 26, "AZ": 51, "BA": 52, "ZZ": 701, "AAA": 702, "ZZZ": 18277} {
		got, ok := colIndex(letters)
		if !ok || got != want {
			t.Errorf("colIndex(%q) = %d, %v; want %d", letters, got, ok, want)
		}
	}
	for _, bad := range []string{"", "A1", "AAAA", "Ä", "-", "Sheet"} {
		if _, ok := colIndex(bad); ok {
			t.Errorf("colIndex(%q) accepted", bad)
		}
	}
	for i := 0; i <= 18277; i += 7 {
		n := colName(i)
		if back, ok := colIndex(n); !ok || back != i {
			t.Fatalf("round trip %d -> %q -> %d", i, n, back)
		}
	}
	if colName(-1) != "" || colName(25) != "Z" || colName(26) != "AA" || colName(702) != "AAA" {
		t.Fatal("colName edge cases")
	}
}

func TestParseA1(t *testing.T) {
	cases := []struct {
		in                 string
		sheet              string
		hasSheet           bool
		sc, sr, ec, er     int
		whole, single, bad bool
	}{
		{in: "Sheet1!A1:B2", sheet: "Sheet1", hasSheet: true, sc: 0, sr: 0, ec: 1, er: 1},
		{in: "'My Sheet'!$A$1:$B$10", sheet: "My Sheet", hasSheet: true, sc: 0, sr: 0, ec: 1, er: 9},
		{in: "'It''s'!C3", sheet: "It's", hasSheet: true, sc: 2, sr: 2, ec: 2, er: 2, single: true},
		{in: "'a!b'!A1", sheet: "a!b", hasSheet: true, sc: 0, sr: 0, ec: 0, er: 0, single: true},
		{in: " Data 2024 !B2", sheet: "Data 2024", hasSheet: true, sc: 1, sr: 1, ec: 1, er: 1, single: true},
		{in: "A:C", sc: 0, sr: -1, ec: 2, er: -1},
		{in: "c:a", sc: 0, sr: -1, ec: 2, er: -1},
		{in: "2:5", sc: -1, sr: 1, ec: -1, er: 4},
		{in: "A2:C", sc: 0, sr: 1, ec: 2, er: -1},
		{in: "A2:5", sc: 0, sr: 1, ec: -1, er: 4},
		{in: "B2:A1", sc: 0, sr: 0, ec: 1, er: 1},
		{in: "Q1", sc: 16, sr: 0, ec: 16, er: 0, single: true},
		{in: "'My Sheet'", sheet: "My Sheet", hasSheet: true, sc: -1, sr: -1, ec: -1, er: -1, whole: true},
		{in: "Sheet1!", sheet: "Sheet1", hasSheet: true, sc: -1, sr: -1, ec: -1, er: -1, whole: true},
		{in: "Sheet1", bad: true},
		{in: "Scores", bad: true},
		{in: "Sheet1!B", bad: true},
		{in: "A1:B2:C3", bad: true},
		{in: "A:5", bad: true},
		{in: "5:B", bad: true},
		{in: "A0", bad: true},
		{in: "'unterminated!A1", bad: true},
		{in: "'x'A1", bad: true},
		{in: "!A1", bad: true},
		{in: "", bad: true},
	}
	for _, c := range cases {
		r, err := parseA1(c.in)
		if c.bad {
			if err == nil {
				t.Errorf("parseA1(%q) = %+v, want an error", c.in, r)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseA1(%q): %v", c.in, err)
			continue
		}
		if r.Sheet != c.sheet || r.HasSheet != c.hasSheet || r.StartCol != c.sc || r.StartRow != c.sr || r.EndCol != c.ec || r.EndRow != c.er {
			t.Errorf("parseA1(%q) = %+v", c.in, r)
		}
		if r.wholeSheet() != c.whole || r.singleCell() != c.single {
			t.Errorf("parseA1(%q): whole=%v single=%v", c.in, r.wholeSheet(), r.singleCell())
		}
	}
}

func gridJSON(t *testing.T, g gridRange) string {
	t.Helper()
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGridRangeConversion(t *testing.T) {
	cases := map[string]string{
		"A1:B2":     `{"sheetId":0,"startRowIndex":0,"endRowIndex":2,"startColumnIndex":0,"endColumnIndex":2}`,
		"C5":        `{"sheetId":0,"startRowIndex":4,"endRowIndex":5,"startColumnIndex":2,"endColumnIndex":3}`,
		"A:C":       `{"sheetId":0,"startColumnIndex":0,"endColumnIndex":3}`,
		"2:5":       `{"sheetId":0,"startRowIndex":1,"endRowIndex":5}`,
		"B2:D":      `{"sheetId":0,"startRowIndex":1,"startColumnIndex":1,"endColumnIndex":4}`,
		"'X'":       `{"sheetId":0}`,
		"$AA$10:AB": `{"sheetId":0,"startRowIndex":9,"startColumnIndex":26,"endColumnIndex":28}`,
	}
	for in, want := range cases {
		r, err := parseA1(in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got := gridJSON(t, r.grid(0)); got != want {
			t.Errorf("grid(%q) = %s, want %s", in, got, want)
		}
	}
	// Round trips through A1 text keep the same GridRange.
	titles := map[int]string{0: "Sheet1", 9: "My Sheet", 3: "It's"}
	for _, in := range []string{"A1:B2", "C5", "A:C", "2:5", "B2:D", "ZZ100:AAA200"} {
		r, _ := parseA1(in)
		for id := range titles {
			g := r.grid(id)
			text := g.a1(titles)
			back, err := parseA1(text)
			if err != nil {
				t.Fatalf("%s -> %s: %v", in, text, err)
			}
			if back.Sheet != titles[id] || gridJSON(t, back.grid(id)) != gridJSON(t, g) {
				t.Errorf("round trip %s on %q -> %s -> %+v", in, titles[id], text, back)
			}
		}
	}
}

func TestGridRangeA1Text(t *testing.T) {
	titles := map[int]string{0: "Sheet1", 5: "My Sheet"}
	cases := []struct {
		g    gridRange
		want string
	}{
		{gridRange{SheetID: 5}, "'My Sheet'"},
		{gridRange{SheetID: 0}, "'Sheet1'"}, // a whole tab is always quoted: bare Sheet1 could be a named range
		{gridRange{SheetID: 0, StartRowIndex: intp(0), EndRowIndex: intp(1), StartColumnIndex: intp(0), EndColumnIndex: intp(1)}, "Sheet1!A1"},
		{gridRange{SheetID: 0, StartColumnIndex: intp(0), EndColumnIndex: intp(3)}, "Sheet1!A:C"},
		{gridRange{SheetID: 0, EndColumnIndex: intp(2)}, "Sheet1!A:B"},
		{gridRange{SheetID: 0, StartRowIndex: intp(1), EndRowIndex: intp(5)}, "Sheet1!2:5"},
		{gridRange{SheetID: 5, StartRowIndex: intp(1), StartColumnIndex: intp(1), EndColumnIndex: intp(4)}, "'My Sheet'!B2:D"},
		{gridRange{SheetID: 0, StartRowIndex: intp(4)}, "Sheet1!A5:ZZZ"},
		{gridRange{SheetID: 99, StartRowIndex: intp(0), EndRowIndex: intp(2), StartColumnIndex: intp(0), EndColumnIndex: intp(2)}, "'Sheet ID 99'!A1:B2"},
	}
	for _, c := range cases {
		if got := c.g.a1(titles); got != c.want {
			t.Errorf("a1(%s) = %q, want %q", gridJSON(t, c.g), got, c.want)
		}
	}
}

func TestQuoteSheet(t *testing.T) {
	for in, want := range map[string]string{
		"Sheet1": "Sheet1", "_data": "_data", "Grades2024": "Grades2024",
		"My Sheet": "'My Sheet'", "It's": "'It''s'", "Q1": "'Q1'", "ab12": "'ab12'", "R1C1": "'R1C1'", "rc": "'rc'",
		"1st": "'1st'", "Ünïcode": "'Ünïcode'", "a-b": "'a-b'",
	} {
		if got := quoteSheet(in); got != want {
			t.Errorf("quoteSheet(%q) = %q, want %q", in, got, want)
		}
	}
	if cellA1("My Sheet", 1, 27) != "'My Sheet'!AB2" || cellA1("", 0, 0) != "A1" {
		t.Fatal("cellA1")
	}
}

func TestIsBareName(t *testing.T) {
	for in, want := range map[string]bool{
		"Scores": true, "My Data": true, "Sheet1": true, "A1": false, "A1:B2": false, "'Archive'": false, "Archive!A1": false, "": false,
	} {
		if got := isBareName(in); got != want {
			t.Errorf("isBareName(%q) = %v", in, got)
		}
	}
}

func TestClampRows(t *testing.T) {
	cases := []struct {
		in, want string
		clamped  bool
	}{
		{"A1:Z1000", "A1:Z1000", false},
		{"A1:Z1001", "A1:Z1000", true},
		{"A:C", "A1:C1000", true},
		{"'My Sheet'!B:D", "'My Sheet'!B1:D1000", true},
		{"'My Sheet'", "'My Sheet'!1:1000", true},
		{"Sheet1!A5:C", "Sheet1!A5:C1004", true},
		{"1:5000", "1:1000", true},
		{"10:20", "10:20", false},
		{"B7", "B7", false},
		{"Sheet1", "Sheet1", false}, // a sheet or named range name: cannot clamp without metadata
		{"Scores", "Scores", false},
	}
	for _, c := range cases {
		got, clamped := clampRows(c.in, 1000)
		if got != c.want || clamped != c.clamped {
			t.Errorf("clampRows(%q) = %q, %v; want %q, %v", c.in, got, clamped, c.want, c.clamped)
		}
	}
}

func TestRangeHelpers(t *testing.T) {
	if title, r, c, ok := startOf("'My Sheet'!C4:F9"); !ok || title != "My Sheet" || r != 3 || c != 2 {
		t.Fatalf("startOf: %q %d %d %v", title, r, c, ok)
	}
	if _, r, c, ok := startOf("Sheet1!3:9"); !ok || r != 2 || c != 0 {
		t.Fatalf("startOf rows: %d %d %v", r, c, ok)
	}
	if got := tightRange("'My Sheet'!C4:Z1000", 3, 2); got != "'My Sheet'!C4:D6" {
		t.Fatalf("tightRange = %q", got)
	}
	if got := tightRange("Sheet1!B2:B9", 1, 1); got != "Sheet1!B2" {
		t.Fatalf("tightRange single = %q", got)
	}
	if got := tightRange("Sheet1!A1:B2", 0, 0); got != "" {
		t.Fatalf("tightRange empty = %q", got)
	}
	if n, ok := cellCount("Sheet1!A1:C10"); !ok || n != 30 {
		t.Fatalf("cellCount = %d %v", n, ok)
	}
	if _, ok := cellCount("A:C"); ok {
		t.Fatal("open range has no cell count")
	}
	g := gridRange{StartRowIndex: intp(2), EndRowIndex: intp(5), StartColumnIndex: intp(1)}
	if r, ok := g.rows(); !ok || r != 3 {
		t.Fatal("rows")
	}
	if _, ok := g.cols(); ok {
		t.Fatal("open cols")
	}
}

func TestHexColors(t *testing.T) {
	c, err := parseHexColor("x", "#FF8000")
	if err != nil || c["red"] != 1.0 || c["green"] != 0.502 || c["blue"] != 0.0 {
		t.Fatalf("parseHexColor = %v %v", c, err)
	}
	if c, err := parseHexColor("x", "fff"); err != nil || c["blue"] != 1.0 {
		t.Fatalf("short hex: %v %v", c, err)
	}
	for _, bad := range []string{"red", "#12345", "#GGGGGG", ""} {
		if _, err := parseHexColor("x", bad); err == nil {
			t.Errorf("parseHexColor(%q) accepted", bad)
		}
	}
	if got := hexColor(map[string]any{"rgbColor": map[string]any{"red": 1.0, "green": 0.502}}); got != "#FF8000" {
		t.Fatalf("hexColor = %q", got)
	}
	if hexColor(map[string]any{"themeColor": "ACCENT1"}) != "accent1" || hexColor(nil) != "" {
		t.Fatal("hexColor theme/nil")
	}
}

func TestSpans(t *testing.T) {
	got := spans([]int{5, 1, 2, 3, 9, 2}, true)
	want := []span{{9, 10}, {5, 6}, {1, 4}}
	if len(got) != len(want) {
		t.Fatalf("spans = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("spans = %v", got)
		}
	}
	// Rows 2-4 (idx 1..3) and 10 (idx 9) deleted: an insert before original
	// row 8 (idx 7) lands at idx 4.
	if n := deletedBefore(got, 7); n != 4 {
		t.Fatalf("deletedBefore = %d", n)
	}
	if describeSpans(spans([]int{2, 3, 4, 7}, false), "COLUMNS") != "C:E, H" || describeSpans(spans([]int{0, 4, 5}, false), "ROWS") != "1, 5-6" {
		t.Fatal("describeSpans")
	}
}

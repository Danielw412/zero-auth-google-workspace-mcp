package docs

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestU16(t *testing.T) {
	if u16("abc") != 3 || u16("é") != 1 || u16("a😀b") != 4 || u16("") != 0 {
		t.Fatal("utf-16 lengths")
	}
}

func TestSampleIndices(t *testing.T) {
	c := sampleTab().content()
	if got := endIndex(c); got != 111 {
		t.Fatalf("total length %d", got)
	}
	if c[2].StartIndex != 6 || c[2].EndIndex != 32 || c[9].StartIndex != 76 || c[9].EndIndex != 101 {
		t.Fatalf("indices %+v %+v", c[2], c[9])
	}
}

func TestAlignedText(t *testing.T) {
	b := newBody().para("Hi").paragraph("NORMAL_TEXT", nil, "a", ParagraphElement{InlineObjectElement: &InlineRef{InlineObjectID: "img"}}, "b").para("")
	got := alignedText(b.content, 0)
	if got != "Hi\na\uFFFCb\n\n" {
		t.Fatalf("%q", got)
	}
	// offset n is index n+1: "b" is at offset 5 and index 6
	if len([]rune(got[:strings.Index(got, "b")])) != 5 || b.content[2].Paragraph.Elements[2].StartIndex != 6 {
		t.Fatal("alignment")
	}
}

func TestReadableText(t *testing.T) {
	tab := sampleTab()
	got := newRenderer(tab, false, false).document(tab.content(), true)
	want := "# Plan\n\nRead chapter 3 and notes (https://example.com/n).\n\n- Apples\n  - Green\n1. First\n2. Second\n\n## Details\n\nBody text\n\n" +
		"| Name | Grade |\n| Ana | A |\n\n# Other\n\nEnd\n\n--- Header (kix.h1) ---\nHeader!\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestMarkdownRendering(t *testing.T) {
	tab := sampleTab()
	got := newRenderer(tab, true, false).document(tab.content(), false)
	for _, want := range []string{
		"# Plan\n", "Read **chapter 3** and [notes](https://example.com/n).", "| Name | Grade |\n| --- | --- |\n| Ana | A |", "  - Green", "2. Second",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Header!") {
		t.Fatal("markdown body should not include headers")
	}
}

func TestInlineStylesLinksChipsAndColors(t *testing.T) {
	red := &OptionalColor{Color: &struct {
		RGBColor *RGB `json:"rgbColor,omitempty"`
	}{RGBColor: &RGB{Red: 1}}}
	link := &Link{URL: "https://x.test/a b"}
	person := ParagraphElement{Person: &struct {
		PersonProperties struct {
			Name  string `json:"name"`
			Email string `json:"email"`
		} `json:"personProperties"`
	}{}}
	person.Person.PersonProperties.Name, person.Person.PersonProperties.Email = "Ana", "ana@example.com"
	b := newBody().paragraph("NORMAL_TEXT", nil,
		run{"one ", TextStyle{Link: link, Bold: true}}, run{"two", TextStyle{Link: link, Italic: true}}, " ",
		run{"red", TextStyle{ForegroundColor: red}}, " ", run{"x`y", TextStyle{WeightedFontFamily: &FontFamily{FontFamily: "Courier New"}}},
		" ", person, " ", run{"gone", TextStyle{Strikethrough: true}})
	p := b.content[1].Paragraph
	md := newRenderer(nil, true, true).inline(p, false)
	want := "[**one** *two*](<https://x.test/a%20b>) red [color: #ff0000] ``x`y`` [Ana](mailto:ana@example.com) ~~gone~~"
	if md != want {
		t.Fatalf("markdown\n got %q\nwant %q", md, want)
	}
	plain := newRenderer(nil, false, false).inline(p, false)
	if plain != "one two (https://x.test/a b) red x`y Ana <ana@example.com> gone" {
		t.Fatalf("plain %q", plain)
	}
}

func TestChecklistAndFootnotes(t *testing.T) {
	b := newBody().
		paragraph("NORMAL_TEXT", &Bullet{ListID: "cl"}, run{"done", TextStyle{Strikethrough: true}}).
		paragraph("NORMAL_TEXT", &Bullet{ListID: "cl"}, "todo").
		paragraph("NORMAL_TEXT", nil, "See", ParagraphElement{FootnoteReference: &FootnoteRef{FootnoteID: "fn1", FootnoteNumber: "1"}})
	tab := b.tab()
	var cl List
	cl.ListProperties.NestingLevels = make([]struct {
		GlyphType   string  `json:"glyphType,omitempty"`
		GlyphSymbol *string `json:"glyphSymbol,omitempty"`
	}, 1)
	tab.Lists = map[string]List{"cl": cl}
	tab.Footnotes = map[string]Segment{"fn1": {Content: newBody().para("A note").content[1:]}}
	got := newRenderer(tab, true, false).document(tab.content(), false)
	want := "- [x] done\n- [ ] todo\n\nSee[^1]\n\n[^1]: A note\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
}

func TestRenderTabs(t *testing.T) {
	d := &Document{Title: "T", Tabs: []Tab{
		{TabProperties: TabProperties{TabID: "t.0", Title: "One"}, DocumentTab: newBody().para("first").tab(),
			ChildTabs: []Tab{{TabProperties: TabProperties{TabID: "t.1", Title: "Kid"}, DocumentTab: newBody().para("second").tab()}}},
	}}
	tabs := d.documentTabs()
	if len(tabs) != 2 || tabs[1].Level != 1 || d.findTab("t.1") == nil {
		t.Fatalf("tabs %+v", tabs)
	}
	got := renderTabs(tabs, false, false, false)
	if !strings.Contains(got, "=== Tab: One (tab_id: t.0) ===\n\nfirst") || !strings.Contains(got, "=== Tab:   Kid (tab_id: t.1) ===\n\nsecond") {
		t.Fatalf("%s", got)
	}
	if md := renderTabs(tabs, true, false, false); !strings.Contains(md, "# One\n\nfirst") || !strings.Contains(md, "# Kid\n\nsecond") {
		t.Fatalf("%s", md)
	}
	// a legacy response without tabs is one tab
	legacy := &Document{Title: "L", DocumentTab: *newBody().para("x").tab()}
	if lt := legacy.documentTabs(); len(lt) != 1 || alignedText(lt[0].Doc.content(), 0) != "x\n" {
		t.Fatal("legacy body")
	}
}

func TestFindSection(t *testing.T) {
	c := sampleTab().content()
	s, err := findSection(c, " plan ", 0)
	if err != nil {
		t.Fatal(err)
	}
	if s.Match != 1 || s.End != 10 || s.BodyStart != 6 || s.SectionEnd != 101 {
		t.Fatalf("plan %+v", s)
	}
	s, _ = findSection(c, "Other", 1)
	if s.BodyStart != 107 || s.SectionEnd != 110 || s.Last.StartIndex != 107 {
		t.Fatalf("other %+v", s)
	}
	if _, err := findSection(c, "Plan", 2); err == nil || !strings.Contains(err.Error(), `Available headings: "Plan", "Details", "Other"`) {
		t.Fatalf("level filter: %v", err)
	}
	dup := newBody().heading(2, "A").para("x").heading(2, "A").content
	if _, err := findSection(dup, "a", 0); err == nil || !strings.Contains(err.Error(), "matches 2 headings") {
		t.Fatalf("ambiguous: %v", err)
	}
}

func TestComments(t *testing.T) {
	md := "Hello world\n"
	got := commentsInline(md, []mdComment{
		{Author: "Ana", Content: "Nice", Anchor: "world", Replies: [][2]string{{"Bo", "Thanks"}}},
		{Author: "Cy", Content: "General"},
	})
	want := "Hello world[^c1]\n\n[^c1]: **Ana**: Nice\n    - **Bo**: Thanks\n\n## Comments\n\n- **Cy**: General\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
}

// ---------------------------------------------------------------------------
// Markdown writer

func TestParseInline(t *testing.T) {
	spans := parseInline("a **b** *c* `d` [e](http://x \"t\") ~~f~~ \\*g\\* snake_case_x ***h***")
	var text strings.Builder
	var styled []string
	for _, s := range spans {
		text.WriteString(s.text)
		switch {
		case s.bold && s.italic:
			styled = append(styled, "bi:"+s.text)
		case s.bold:
			styled = append(styled, "b:"+s.text)
		case s.italic:
			styled = append(styled, "i:"+s.text)
		case s.code:
			styled = append(styled, "c:"+s.text)
		case s.link != "":
			styled = append(styled, "l:"+s.text+"="+s.link)
		case s.strike:
			styled = append(styled, "s:"+s.text)
		}
	}
	if text.String() != "a b c d e f *g* snake_case_x h" {
		t.Fatalf("text %q", text.String())
	}
	if want := []string{"b:b", "i:c", "c:d", "l:e=http://x", "s:f", "bi:h"}; !reflect.DeepEqual(styled, want) {
		t.Fatalf("styles %v", styled)
	}
	if s := parseInline("line one  \nline two\nthree"); len(s) != 1 || s[0].text != "line one\nline two three" {
		t.Fatalf("breaks %+v", s)
	}
	if s := parseInline("**unclosed and 2 * 3"); len(s) != 1 || s[0].text != "**unclosed and 2 * 3" {
		t.Fatalf("literal %+v", s)
	}
}

func TestMarkdownRequests(t *testing.T) {
	reqs := markdownRequests("# Title\n\nHello **world**\n\n- a\n  - b\n", "", 1)
	got := js(reqs)
	for _, want := range []string{
		`{"insertText":{"location":{"index":1},"text":"Title\n"}}`,
		`{"updateParagraphStyle":{"fields":"namedStyleType","paragraphStyle":{"namedStyleType":"HEADING_1"},"range":{"endIndex":7,"startIndex":1}}}`,
		`{"insertText":{"location":{"index":7},"text":"Hello world\n"}}`,
		`{"updateTextStyle":{"fields":"bold","range":{"endIndex":18,"startIndex":13},"textStyle":{"bold":true}}}`,
		`{"insertText":{"location":{"index":19},"text":"a\n"}}`,
		`{"insertText":{"location":{"index":21},"text":"\tb\n"}}`,
		`{"createParagraphBullets":{"bulletPreset":"BULLET_DISC_CIRCLE_SQUARE","range":{"endIndex":24,"startIndex":19}}}`,
		// the bullet request removes the nesting tab, so the list ends at 23
		`{"updateParagraphStyle":{"fields":"spaceBelow","paragraphStyle":{"spaceBelow":{"magnitude":12,"unit":"PT"}},"range":{"endIndex":23,"startIndex":22}}}`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in\n%s", want, got)
		}
	}
	if markdownRequests("  \n", "", 1) != nil {
		t.Fatal("empty markdown")
	}
}

func TestMarkdownBlocks(t *testing.T) {
	blocks := parseMarkdown("Intro\ncontinued\n\n```go\ncode\n```\n> quote\n---\n1. one\n2. two\n- [ ] task\n- [x] done\n\n| A | B |\n|---|:-:|\n| 1 |\n")
	var kinds []string
	for _, b := range blocks {
		kinds = append(kinds, b.kind)
	}
	if strings.Join(kinds, ",") != "para,code,quote,hr,list,table" {
		t.Fatalf("kinds %v", kinds)
	}
	if blocks[0].text != "Intro\ncontinued" || blocks[1].text != "code" || !blocks[4].ordered || len(blocks[4].items) != 4 || !blocks[4].items[3].task {
		t.Fatalf("blocks %+v", blocks)
	}
	if !reflect.DeepEqual(blocks[5].rows, [][]string{{"A", "B"}, {"1", ""}}) {
		t.Fatalf("table %v", blocks[5].rows)
	}
	tasks := markdownRequests("- [ ] a\n- [x] b\n", "t.1", 1)
	if !strings.Contains(js(tasks), `"bulletPreset":"BULLET_CHECKBOX","range":{"endIndex":5,"startIndex":1,"tabId":"t.1"}`) {
		t.Fatalf("tasks %s", js(tasks))
	}
}

func TestMarkdownTable(t *testing.T) {
	reqs := markdownRequests("| A | B |\n|---|---|\n| 1 | 2 |\n\nafter\n", "", 1)
	got := js(reqs)
	// 2x2 table at 1: cell (r,c) paragraph at 1+4+r*5+2c, filled last to first
	order := []string{
		`{"insertTable":{"columns":2,"location":{"index":1},"rows":2}}`,
		`{"insertText":{"location":{"index":12},"text":"2"}}`,
		`{"insertText":{"location":{"index":10},"text":"1"}}`,
		`{"insertText":{"location":{"index":7},"text":"B"}}`,
		`{"updateTextStyle":{"fields":"bold","range":{"endIndex":8,"startIndex":7},"textStyle":{"bold":true}}}`,
		`{"insertText":{"location":{"index":5},"text":"A"}}`,
		// the table ends at 1+3+2*5 = 14, plus 4 inserted characters
		`{"insertText":{"location":{"index":18},"text":"after\n"}}`,
	}
	last := -1
	for _, want := range order {
		i := strings.Index(got, want)
		if i < 0 || i < last {
			t.Fatalf("missing or out of order %s in\n%s", want, got)
		}
		last = i
	}
}

func TestSectionMarkdownRequests(t *testing.T) {
	c := sampleTab().content()
	s, _ := findSection(c, "Details", 0)
	reqs := sectionMarkdownRequests(s, "New *text*", false, "")
	got := js(reqs)
	if !strings.HasPrefix(got, `[{"deleteContentRange":{"range":{"endIndex":101,"startIndex":66}}},{"insertText":{"location":{"index":66},"text":"New text\n"}}`) {
		t.Fatalf("replace %s", got)
	}
	// appending to the last section, which ends at the body end: split the last paragraph first
	s, _ = findSection(c, "Other", 0)
	got = js(sectionMarkdownRequests(s, "More", true, ""))
	if !strings.HasPrefix(got, `[{"insertText":{"location":{"index":110},"text":"\n"}},{"insertText":{"location":{"index":111},"text":"More\n"}}`) {
		t.Fatalf("append %s", got)
	}
}

// ---------------------------------------------------------------------------
// Request builders and operations

func TestTextAndParagraphStyle(t *testing.T) {
	st, fields, err := TextStyleArgs{Bold: ptr(true), FontSize: ptr(12.5), FontFamily: ptr("Arial"), FontWeight: ptr(700),
		TextColor: ptr("#FF0000"), LinkURL: ptr("https://a.b"), BaselineOffset: ptr("superscript")}.build()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(fields, ",") != "bold,fontSize,weightedFontFamily,foregroundColor,link,baselineOffset" ||
		js(st["foregroundColor"]) != `{"color":{"rgbColor":{"blue":0,"green":0,"red":1}}}` || st["baselineOffset"] != "SUPERSCRIPT" {
		t.Fatalf("%v %s", fields, js(st))
	}
	for _, bad := range []TextStyleArgs{
		{FontWeight: ptr(700)}, {TextColor: ptr("red")}, {LinkURL: ptr("x"), ClearLink: ptr(true)}, {FontSize: ptr(0.5)}, {LinkURL: ptr("javascript:x")},
	} {
		if _, _, err := bad.build(); err == nil {
			t.Fatalf("want error for %+v", bad)
		}
	}
	if _, f, _ := (TextStyleArgs{ClearLink: ptr(true)}).build(); strings.Join(f, ",") != "link" {
		t.Fatal("clear_link")
	}
	ps, pf, err := ParagraphStyleArgs{HeadingLevel: ptr(2), Alignment: "center", LineSpacing: ptr(1.5), SpaceBelow: ptr(6.0),
		BorderEdges: []string{"bottom"}, BorderColor: ptr("#00ff00")}.build()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(pf, ",") != "namedStyleType,alignment,lineSpacing,spaceBelow,borderBottom" || ps["namedStyleType"] != "HEADING_2" ||
		ps["lineSpacing"] != 150.0 || js(ps["borderBottom"]) != `{"color":{"color":{"rgbColor":{"blue":0,"green":1,"red":0}}},"dashStyle":"SOLID","padding":{"magnitude":4,"unit":"PT"},"width":{"magnitude":1,"unit":"PT"}}` {
		t.Fatalf("%v %s", pf, js(ps))
	}
	if _, _, err := (ParagraphStyleArgs{BorderEdges: []string{"diagonal"}}).build(); err == nil {
		t.Fatal("bad edge")
	}
}

func TestBulletNesting(t *testing.T) {
	reqs, err := bulletRequests(10, 30, "ORDERED", 2, []int{20, 10}, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"insertText":{"location":{"index":10},"text":"\t\t"}},{"insertText":{"location":{"index":22},"text":"\t\t"}},` +
		`{"createParagraphBullets":{"bulletPreset":"NUMBERED_DECIMAL_ALPHA_ROMAN","range":{"endIndex":34,"startIndex":10}}}]`
	if js(reqs) != want {
		t.Fatalf("%s", js(reqs))
	}
	if _, err := bulletRequests(1, 2, "UNORDERED", 0, nil, "NOPE", "", ""); err == nil {
		t.Fatal("bad preset")
	}
}

func TestDecodeAndBuildOperations(t *testing.T) {
	ops, err := decodeOperations([]byte(`[
		{"type":"insert_text","end_of_segment":true,"text":"Hi\n","tab_id":"t.1"},
		{"type":"replace_text","start_index":0,"end_index":5,"text":"New"},
		{"type":"format_text","start_index":1,"end_index":4,"bold":true,"segment_id":"kix.f"},
		{"type":"update_paragraph_style","start_index":1,"end_index":4,"named_style_type":"TITLE"},
		{"type":"create_bullets","start_index":1,"end_index":9,"list_type":"NONE"},
		{"type":"insert_table","index":0,"rows":2,"columns":3},
		{"type":"insert_page_break","end_of_segment":true},
		{"type":"find_replace","find_text":"{{X}}","replace_text":"y","match_case":true,"tab_id":"t.2"},
		{"type":"merge_table_cells","table_start_index":5,"row_index":0,"column_index":0,"row_span":1,"column_span":2},
		{"type":"insert_table_row","table_start_index":5,"row_index":1},
		{"type":"update_table_cell_style","table_start_index":5,"background_color":"#EEEEEE","row_index":0,"column_index":1},
		{"type":"update_document_style","margin_top":36,"document_mode":"pageless"},
		{"type":"create_header_footer","section_type":"footer"},
		{"type":"insert_doc_tab","title":"New","index":1},
		{"type":"delete_named_range","named_range_name":"r"}
	]`))
	if err != nil {
		t.Fatal(err)
	}
	var all []request
	for i := range ops {
		r, _, err := ops[i].build()
		if err != nil {
			t.Fatalf("op %d: %v", i, err)
		}
		all = append(all, r...)
	}
	got := js(all)
	for _, want := range []string{
		`{"insertText":{"endOfSegmentLocation":{"tabId":"t.1"},"text":"Hi\n"}}`,
		`{"deleteContentRange":{"range":{"endIndex":5,"startIndex":1}}},{"insertText":{"location":{"index":1},"text":"New"}}`,
		`{"updateTextStyle":{"fields":"bold","range":{"endIndex":4,"segmentId":"kix.f","startIndex":1},"textStyle":{"bold":true}}}`,
		`"paragraphStyle":{"namedStyleType":"TITLE"}`,
		`{"deleteParagraphBullets":{"range":{"endIndex":9,"startIndex":1}}}`,
		`{"insertTable":{"columns":3,"location":{"index":1},"rows":2}}`,
		`{"insertPageBreak":{"endOfSegmentLocation":{}}}`,
		`{"replaceAllText":{"containsText":{"matchCase":true,"text":"{{X}}"},"replaceText":"y","tabsCriteria":{"tabIds":["t.2"]}}}`,
		`{"mergeTableCells":{"tableRange":{"columnSpan":2,"rowSpan":1,"tableCellLocation":{"columnIndex":0,"rowIndex":0,"tableStartLocation":{"index":5}}}}}`,
		`{"insertTableRow":{"insertBelow":true,"tableCellLocation":{"columnIndex":0,"rowIndex":1,"tableStartLocation":{"index":5}}}}`,
		`"tableRange":{"columnSpan":1,"rowSpan":1,"tableCellLocation":{"columnIndex":1,"rowIndex":0,"tableStartLocation":{"index":5}}}`,
		`{"updateDocumentStyle":{"documentStyle":{"documentFormat":{"documentMode":"PAGELESS"},"marginTop":{"magnitude":36,"unit":"PT"}},"fields":"marginTop,documentFormat"}}`,
		`{"createFooter":{"type":"DEFAULT"}}`,
		`{"addDocumentTab":{"tabProperties":{"index":1,"title":"New"}}}`,
		`{"deleteNamedRange":{"name":"r"}}`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in\n%s", want, got)
		}
	}
	for _, bad := range []string{
		`[{"type":"insert_text","text":"x"}]`,
		`[{"type":"insert_text","index":1,"end_of_segment":true,"text":"x"}]`,
		`[{"type":"format_text","start_index":3,"end_index":2,"bold":true}]`,
		`[{"type":"format_text","start_index":1,"end_index":2}]`,
		`[{"type":"insert_table","index":1,"rows":0,"columns":2}]`,
	} {
		ops, err := decodeOperations([]byte(bad))
		if err == nil {
			_, _, err = ops[0].build()
		}
		if err == nil {
			t.Fatalf("want error for %s", bad)
		}
	}
	if _, err := decodeOperations([]byte(`[{"type":"insert_text","idx":1}]`)); err == nil || !strings.Contains(err.Error(), `unknown field "idx"`) {
		t.Fatalf("unknown field: %v", err)
	}
	if _, err := decodeOperations([]byte(`[{"type":"explode"}]`)); err == nil || !strings.Contains(err.Error(), "unknown type") {
		t.Fatalf("unknown type: %v", err)
	}
}

func TestAnchors(t *testing.T) {
	c := newBody().heading(2, "Results").para("Revenue 😀 grew").heading(2, "End").content
	ops := []operation{
		{Type: "insert_text", AfterHeading: ptr("results")},
		{Type: "insert_text", AnchorText: ptr("grew"), AnchorPosition: "before"},
		{Type: "insert_text", BeforeHeading: ptr("End")},
	}
	var got []int
	for i := range ops {
		idx, err := resolveAnchor(c, &ops[i])
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, idx)
		ops[i].Index = &idx
	}
	// "Results\n" is 1-9; "Revenue 😀 " is 11 UTF-16 units after 9
	if !reflect.DeepEqual(got, []int{9, 20, 25}) {
		t.Fatalf("anchors %v", got)
	}
	orderAnchored(ops)
	if *ops[0].Index != 25 || *ops[2].Index != 9 {
		t.Fatal("order")
	}
	if _, err := resolveAnchor(c, &operation{AnchorText: ptr("e")}); err == nil || !strings.Contains(err.Error(), "matches") {
		t.Fatalf("ambiguous: %v", err)
	}
	if _, err := resolveAnchor(c, &operation{AfterHeading: ptr("Nope")}); err == nil {
		t.Fatal("missing heading")
	}
}

func TestTableFillAndBold(t *testing.T) {
	rows := [][]string{{"H1", "H2"}, {"", "x😀"}}
	fills, total := tableFill(rows, 10, "", false)
	if total != 7 || js(fills) != `[{"insertText":{"location":{"index":21},"text":"x😀"}},{"insertText":{"location":{"index":16},"text":"H2"}},{"insertText":{"location":{"index":14},"text":"H1"}}]` {
		t.Fatalf("%d %s", total, js(fills))
	}
	bolded := js(boldFirstRow(fills, rows, 10, ""))
	if strings.Count(bolded, `"bold":true`) != 2 || !strings.Contains(bolded, `"range":{"endIndex":18,"startIndex":16}`) {
		t.Fatalf("%s", bolded)
	}
}

func TestInspectSummary(t *testing.T) {
	d := oneTabDoc("doc1", "Notes", sampleTab())
	tab, id, _ := d.tabDoc("")
	out := inspect(d, tab, id, true, 3)
	if out["total_length"] != 111 || out["append_index"] != 110 || id != "t.0" {
		t.Fatalf("%v", out)
	}
	tables := out["tables"].([]map[string]any)
	if len(tables) != 1 || tables[0]["start_index"] != 76 || tables[0]["rows"] != 2 || js(tables[0]["preview"]) != `[["Name","Grade"],["Ana","A"]]` {
		t.Fatalf("tables %v", tables)
	}
	headers := out["headers"].([]map[string]any)
	if headers[0]["segment_id"] != "kix.h1" || headers[0]["variant"] != "DEFAULT" {
		t.Fatalf("headers %v", headers)
	}
	if len(out["elements"].([]map[string]any)) != 12 || len(out["headings"].([]map[string]any)) != 3 {
		t.Fatal("elements/headings")
	}
}

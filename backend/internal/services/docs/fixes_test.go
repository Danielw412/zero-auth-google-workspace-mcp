package docs

import (
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

// Regression tests for the code-review fixes: tab and segment targeting,
// argument validation, revision guards, anchor positions, inserted-text
// normalization and grapheme clusters, list paragraphs, checked tasks, Drive
// images, Markdown escaping and tool kinds.

const tabURL = "https://docs.google.com/document/d/doc1/edit?tab=t.0"

func TestFindReplaceUsesURLTab(t *testing.T) {
	env, log := setup(t, sampleDoc())
	var out map[string]any
	env.CallJSON("find_and_replace_doc", map[string]any{"document_id": tabURL, "find_text": "a", "replace_text": "b"}, &out)
	if r := log.reqs(0); !strings.Contains(r, `"tabsCriteria":{"tabIds":["t.0"]}`) || out["tab_id"] != "t.0" {
		t.Fatalf("URL tab ignored: %s %v", r, out)
	}
	env.CallJSON("find_and_replace_doc", map[string]any{"document_id": tabURL, "find_text": "a", "replace_text": "b", "tab_id": ""}, &out)
	if r := log.reqs(1); strings.Contains(r, "tabsCriteria") || out["tabs"] != "all" {
		t.Fatalf("explicit empty tab_id should replace in every tab: %s %v", r, out)
	}
	env.CallJSON("find_and_replace_doc", map[string]any{"document_id": "doc1", "find_text": "a", "replace_text": "b"}, nil)
	if r := log.reqs(2); strings.Contains(r, "tabsCriteria") {
		t.Fatalf("plain ID: %s", r)
	}
}

func TestBatchUsesURLTab(t *testing.T) {
	env, log := setup(t, sampleDoc())
	env.CallJSON("batch_update_doc", map[string]any{"document_id": tabURL, "operations": []map[string]any{
		{"type": "find_replace", "find_text": "a", "replace_text": "b"},
		{"type": "insert_text", "end_of_segment": true, "text": "x"},
		{"type": "update_document_style", "margin_top": 10},
		{"type": "create_header_footer", "section_type": "header"},
		{"type": "delete_doc_tab", "tab_id": "t.9"},
	}}, nil)
	r := log.reqs(0)
	for _, want := range []string{
		`{"replaceAllText":{"containsText":{"matchCase":false,"text":"a"},"replaceText":"b","tabsCriteria":{"tabIds":["t.0"]}}}`,
		`{"insertText":{"endOfSegmentLocation":{"tabId":"t.0"},"text":"x"}}`,
		`"fields":"marginTop","tabId":"t.0"}`,
		`{"createHeader":{"sectionBreakLocation":{"index":0,"tabId":"t.0"},"type":"DEFAULT"}}`,
		`{"deleteTab":{"tabId":"t.9"}}`,
	} {
		if !strings.Contains(r, want) {
			t.Fatalf("missing %s in %s", want, r)
		}
	}
	// tab_id of tab-management operations is never taken from the URL
	if msg := env.CallErr("batch_update_doc", map[string]any{"document_id": tabURL, "operations": []map[string]any{{"type": "update_doc_tab", "title": "X"}}}); !strings.Contains(msg, "tab_id and title are required") {
		t.Fatal(msg)
	}
	// raw requests are sent unchanged: with a URL tab they must name a tab
	raw := map[string]any{"insertText": map[string]any{"location": map[string]any{"index": 1}, "text": "x"}}
	if msg := env.CallErr("batch_update_doc", map[string]any{"document_id": tabURL, "requests": []any{raw}}); !strings.Contains(msg, `names no tab`) || !strings.Contains(msg, `"t.0"`) {
		t.Fatal(msg)
	}
	n := log.n()
	env.CallJSON("batch_update_doc", map[string]any{"document_id": tabURL, "requests": []any{
		map[string]any{"insertText": map[string]any{"location": map[string]any{"index": 1, "tabId": "t.0"}, "text": "x"}},
		map[string]any{"addDocumentTab": map[string]any{"tabProperties": map[string]any{"title": "T"}}},
	}}, nil)
	env.CallJSON("batch_update_doc", map[string]any{"document_id": "doc1", "requests": []any{raw}}, nil)
	if log.n() != n+2 {
		t.Fatalf("raw requests naming their tab (or without a URL tab) should be sent")
	}
}

func TestOperationTabAndSegmentTargeting(t *testing.T) {
	build := func(js string) (string, error) {
		ops, err := decodeOperations([]byte(js))
		if err != nil {
			return "", err
		}
		r, _, err := ops[0].build()
		return jsOf(r), err
	}
	// an explicit tab without a section break index still targets that tab
	if r, err := build(`[{"type":"create_header_footer","section_type":"footer","tab_id":"t.2"}]`); err != nil ||
		r != `[{"createFooter":{"sectionBreakLocation":{"index":0,"tabId":"t.2"},"type":"DEFAULT"}}]` {
		t.Fatalf("%s %v", r, err)
	}
	if r, err := build(`[{"type":"pin_table_header_rows","table_start_index":2,"pinned_header_rows_count":1,"segment_id":"kix.h1"}]`); err != nil ||
		!strings.Contains(r, `"tableStartLocation":{"index":2,"segmentId":"kix.h1"}`) {
		t.Fatalf("table in a header: %s %v", r, err)
	}
	for js, want := range map[string]string{
		`[{"type":"insert_page_break","end_of_segment":true,"segment_id":"kix.h1"}]`:      "only be inserted in the body",
		`[{"type":"insert_section_break","index":5,"segment_id":"kix.f1"}]`:               "only be inserted in the body",
		`[{"type":"find_replace","find_text":"a","replace_text":"b","segment_id":"kix"}]`: "whole tabs",
		`[{"type":"update_document_style","margin_top":1,"segment_id":"kix.h1"}]`:         "cannot be used with update_document_style",
		`[{"type":"insert_text","index":3,"start_index":3,"end_index":5,"text":"x"}]`:     "not start_index/end_index",
	} {
		if _, err := build(js); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: want %q, got %v", js, want, err)
		}
	}
}

func jsOf(r []request) string { return js(r) }

func TestModifyDocTextRejectsInconsistentRanges(t *testing.T) {
	env, log := setup(t, sampleDoc())
	for want, args := range map[string]map[string]any{
		"end_index must be greater":   {"document_id": "doc1", "start_index": 12, "end_index": 5, "text": "X"},
		"end_index needs start_index": {"document_id": "doc1", "end_index": 5, "text": "X"},
		"must be greater than start":  {"document_id": "doc1", "start_index": 0, "end_index": 1, "text": "X"}, // 0 means 1: empty range
	} {
		if msg := env.CallErr("modify_doc_text", args); !strings.Contains(msg, want) {
			t.Fatalf("want %q, got %q", want, msg)
		}
	}
	if log.n() != 0 {
		t.Fatalf("an inconsistent range must not send any edit: %s", log.reqs(0))
	}
}

func TestEditsAreGuardedByTheRevisionTheyWereComputedFrom(t *testing.T) {
	env, log := setup(t, sampleDoc())
	guard := func(i int) string { return js(log.body(i)["writeControl"]) }
	const rev1 = `{"requiredRevisionId":"rev-1"}`

	env.CallJSON("update_doc_headers_footers", map[string]any{"document_id": "doc1", "section_type": "header", "content": "P3"}, nil)
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "doc1", "end_of_segment": true, "text": "PS", "bold": true}, nil)
	env.CallJSON("update_paragraph_style", map[string]any{"document_id": "doc1", "start_index": 32, "end_index": 45, "list_type": "ORDERED", "list_nesting_level": 1}, nil)
	env.CallJSON("insert_doc_elements", map[string]any{"document_id": "doc1", "element_type": "horizontal_rule", "index": 32}, nil)
	for i := 0; i < 4; i++ {
		if guard(i) != rev1 {
			t.Fatalf("edit %d not guarded: %s %s", i, log.reqs(i), guard(i))
		}
	}
	// plain index edits that read nothing stay unguarded
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "doc1", "start_index": 5, "text": "x"}, nil)
	if guard(4) != "null" {
		t.Fatalf("unexpected guard %s", guard(4))
	}
	// a new header is created under the guard; its text is appended without indices
	log.reply = func(b map[string]any) any {
		if strings.Contains(js(b), "createFooter") {
			return map[string]any{"replies": []map[string]any{{"createFooter": map[string]any{"footerId": "kix.f9"}}}}
		}
		return map[string]any{"replies": []map[string]any{{}}}
	}
	env.CallJSON("update_doc_headers_footers", map[string]any{"document_id": "doc1", "section_type": "footer", "content": "Page"}, nil)
	if guard(5) != rev1 || guard(6) != "null" {
		t.Fatalf("footer guards %s %s", guard(5), guard(6))
	}
	// a refused revision is explained as a concurrent change
	log.reply = func(map[string]any) any {
		return gapitest.Error(400, "badRequest", "The required revision ID rev-1 does not match the latest revision of the document.")
	}
	msg := env.CallErr("update_doc_headers_footers", map[string]any{"document_id": "doc1", "section_type": "header", "content": "P4"})
	if !strings.Contains(msg, "document changed after it was read") || !strings.Contains(msg, "applied none of this edit") {
		t.Fatal(msg)
	}
}

func TestAnchorAfterLastHeadingOrBeforeTableOpensParagraph(t *testing.T) {
	// The heading is the last paragraph: index 7 is the end of the body.
	c := newBody().heading(1, "Intro").content
	op := operation{Type: "insert_text", AfterHeading: ptr("Intro"), Text: ptr("More\n")}
	idx, err := resolveAnchor(c, &op)
	if err != nil || idx != 7 {
		t.Fatalf("%d %v", idx, err)
	}
	op.openParagraph, op.dropBullet = needsParagraph(c, idx)
	op.Index, op.AfterHeading = &idx, nil
	reqs, desc, err := op.build()
	want := js([]request{insertText(6, "\n", "", ""), updateParagraphStyle(7, 8, normalStyle(), []string{"namedStyleType"}, "", ""),
		insertText(7, "More", "", ""), updateTextStyle(7, 11, map[string]any{}, resetFields, "", "")})
	if err != nil || js(reqs) != want || !strings.Contains(desc, "new paragraph") {
		t.Fatalf("got  %s\nwant %s (%s, %v)", js(reqs), want, desc, err)
	}

	// A table follows the heading: its start index is not a legal insertion point.
	c = newBody().heading(1, "Data").table([][]string{{"a"}}).para("after").content
	op = operation{Type: "insert_table", AfterHeading: ptr("Data"), Rows: 1, Columns: 2}
	if idx, err = resolveAnchor(c, &op); err != nil || idx != 6 || c[2].Table == nil || c[2].StartIndex != 6 {
		t.Fatalf("%d %v", idx, err)
	}
	op.openParagraph, op.dropBullet = needsParagraph(c, idx)
	op.Index, op.AfterHeading = &idx, nil
	reqs, _, _ = op.build()
	want = js([]request{insertText(5, "\n", "", ""), updateParagraphStyle(6, 7, normalStyle(), []string{"namedStyleType"}, "", ""),
		insertTable(6, false, 1, 2, "", "")})
	if js(reqs) != want {
		t.Fatalf("got  %s\nwant %s", js(reqs), want)
	}

	// A heading followed by a paragraph keeps inserting at that paragraph's start.
	if open, _ := needsParagraph(sampleTab().content(), 66); open {
		t.Fatal("index 66 starts a paragraph")
	}
	// After a final list item the new paragraph leaves the list.
	c = newBody().item("ul", 0, "Last").content
	op = operation{Type: "insert_text", AnchorText: ptr("Last\n"), Text: ptr("Next")}
	idx, _ = resolveAnchor(c, &op)
	if open, drop := needsParagraph(c, idx); !open || !drop {
		t.Fatalf("list item end %d", idx)
	}

	// Through the tool: the anchored batch carries the opened paragraph.
	env, log := setup(t, oneTabDoc("doc3", "T", newBody().para("x").heading(1, "Intro").tab()))
	env.CallJSON("batch_update_doc", map[string]any{"document_id": "doc3", "operations": []map[string]any{
		{"type": "insert_text", "after_heading": "Intro", "text": "More"}}}, nil)
	if r := log.reqs(0); !strings.HasPrefix(r, `[{"insertText":{"location":{"index":8},"text":"\n"}},`) || !strings.Contains(r, `{"insertText":{"location":{"index":9},"text":"More"}}`) {
		t.Fatalf("%s", r)
	}
}

func TestInsertedTextIsCleaned(t *testing.T) {
	if got := cleanText("a\x01b\r\nc\rd\ue000e\uf8ff\u000bf\tg\x1fh"); got != "ab\nc\nde\u000bf\tgh" {
		t.Fatalf("%q", got)
	}
	env, log := setup(t, sampleDoc())
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "doc1", "start_index": 0, "text": "Hi\ue907!", "bold": true}, nil)
	if r := log.reqs(0); r != `[{"insertText":{"location":{"index":1},"text":"Hi!"}},{"updateTextStyle":{"fields":"bold","range":{"endIndex":4,"startIndex":1},"textStyle":{"bold":true}}}]` {
		t.Fatalf("%s", r)
	}
	if r := js(markdownRequests("**a\ue001b**", "", 1)); !strings.Contains(r, `"text":"ab\n"`) || !strings.Contains(r, `"range":{"endIndex":3,"startIndex":1},"textStyle":{"bold":true}`) {
		t.Fatalf("%s", r)
	}
	rows, err := tableData(mustJSONArg(t, `[["x\ue000y","\u0007z"]]`))
	if err != nil || rows[0][0] != "xy" || rows[0][1] != "z" {
		t.Fatalf("%q %v", rows, err)
	}
}

func TestGraphemeClusterIndices(t *testing.T) {
	// "Cafe\u0301 ok\n" is 1-10, "😀x\n" 10-14, "🇺🇸🇫🇷\n" 14-23.
	doc := oneTabDoc("g1", "G", newBody().para("Cafe\u0301 ok").para("😀x").para("🇺🇸🇫🇷").tab())
	env, log := setup(t, doc)
	for want, args := range map[string]map[string]any{
		"start_index 5 falls inside a grapheme cluster": {"document_id": "g1", "start_index": 5, "text": "X", "bold": true},
		"use index 4 (before the cluster) or 6":         {"document_id": "g1", "start_index": 5, "text": "X", "italic": true},
		"use index 10 (before the cluster) or 12":       {"document_id": "g1", "start_index": 11, "text": "X", "bold": true},
		"start_index 16 falls inside":                   {"document_id": "g1", "start_index": 16, "text": "X", "bold": true},
		"range 2-5 starts or ends inside":               {"document_id": "g1", "start_index": 2, "end_index": 5, "text": "Z", "bold": true},
	} {
		if msg := env.CallErr("modify_doc_text", args); !strings.Contains(msg, want) {
			t.Fatalf("want %q, got %q", want, msg)
		}
	}
	if msg := env.CallErr("create_table_with_data", map[string]any{"document_id": "g1", "table_data": [][]string{{"a"}}, "index": 5}); !strings.Contains(msg, "index 5 falls inside a grapheme cluster") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("insert_doc_elements", map[string]any{"document_id": "g1", "element_type": "list", "index": 16}); !strings.Contains(msg, "index 16 falls inside") {
		t.Fatal(msg)
	}
	if log.n() != 0 {
		t.Fatalf("no edit may be sent: %s", log.reqs(0))
	}
	// between two flags and with no follow-up request the edit goes through
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "g1", "start_index": 18, "text": "X", "bold": true}, nil)
	gets := len(env.Fake.Find("GET", gapi.Docs, "/documents"))
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "g1", "start_index": 5, "text": "X"}, nil)
	if log.n() != 2 || len(env.Fake.Find("GET", gapi.Docs, "/documents")) != gets {
		t.Fatalf("plain insert should not read the document (%d edits)", log.n())
	}

	for _, c := range []struct {
		before string
		after  rune
		brk    bool
	}{
		{"a", 'b', true}, {"e", '\u0301', false}, {"\n", '\u0301', true}, {"👨\u200d", '👩', false}, {"👍", 0x1F3FD, false},
		{"1", '\uFE0F', false}, {"🇺", '🇸', false}, {"🇺🇸", '🇫', true}, {"\u1100", '\u1161', false}, {"가", '\u11A8', false}, {"각", '\u11A8', false}, {"각", '\u1161', true},
	} {
		if got := graphemeBreak([]rune(c.before), c.after); got != c.brk {
			t.Errorf("graphemeBreak(%q, %q) = %v", c.before, c.after, got)
		}
	}
}

func TestListInsertionOpensParagraph(t *testing.T) {
	// "Intro\n" 1-7, "\n" 7-8, "Item\n" 8-13 (a list item)
	c := newBody().heading(1, "Intro").para("").item("ul", 0, "Item").content
	items := []string{"One", "Two"}
	for _, tc := range []struct {
		index, start int
		insert       string
		dropsBullet  bool
	}{
		{6, 7, "\nOne\nTwo", false},   // end of a non-empty paragraph
		{7, 7, "One\nTwo", false},     // an empty paragraph
		{1, 1, "One\nTwo\n", false},   // start of a paragraph
		{3, 4, "\nOne\nTwo\n", false}, // middle of a paragraph
		{8, 8, "One\nTwo\n", true},    // start of a list item
	} {
		reqs, start := listRequests(c, tc.index, items, "BULLET_DISC_CIRCLE_SQUARE", "")
		r := js(reqs)
		if start != tc.start || js(reqs[0]) != js(insertText(tc.index, tc.insert, "", "")) ||
			!strings.Contains(r, js(rangeOf(tc.start, tc.start+7, "", ""))) || strings.Contains(r, "deleteParagraphBullets") != tc.dropsBullet {
			t.Fatalf("index %d: start %d %s", tc.index, start, r)
		}
	}
	// the review's example: appending to a body ending in "Intro\n"
	env, log := setup(t, oneTabDoc("doc4", "T", newBody().para("Intro").tab()))
	env.CallJSON("insert_doc_elements", map[string]any{"document_id": "doc4", "element_type": "list", "end_of_segment": true, "text": "One\nTwo"}, nil)
	if r := log.reqs(0); !strings.HasPrefix(r, `[{"insertText":{"location":{"index":6},"text":"\nOne\nTwo"}}`) ||
		!strings.Contains(r, `"bulletPreset":"BULLET_DISC_CIRCLE_SQUARE","range":{"endIndex":14,"startIndex":7}`) {
		t.Fatalf("%s", r)
	}
}

func TestMarkdownTaskCheckedState(t *testing.T) {
	items := parseMarkdown("- [ ] todo\n- [X] done\n")[0].items
	if items[0].checked || !items[1].checked || items[1].text != "done" {
		t.Fatalf("%+v", items)
	}
	r := js(markdownRequests("- [ ] a\n- [x] b\n", "", 1))
	if !strings.Contains(r, `{"updateTextStyle":{"fields":"strikethrough","range":{"endIndex":4,"startIndex":3},"textStyle":{"strikethrough":true}}}`) ||
		strings.Count(r, `"strikethrough":true`) != 1 || !strings.Contains(r, "BULLET_CHECKBOX") {
		t.Fatalf("checked task %s", r)
	}
	// a list mixing tasks and plain items keeps the boxes as text
	r = js(markdownRequests("- [x] a\n- b\n", "", 1))
	if !strings.Contains(r, `"text":"[x] a\n"`) || !strings.Contains(r, "BULLET_DISC_CIRCLE_SQUARE") {
		t.Fatalf("mixed list %s", r)
	}
	// and the checked item reads back as checked
	b := newBody().paragraph("NORMAL_TEXT", &Bullet{ListID: "cl"}, run{"b", TextStyle{Strikethrough: true}})
	tab := b.tab()
	var cl List
	cl.ListProperties.NestingLevels = make([]struct {
		GlyphType   string  `json:"glyphType,omitempty"`
		GlyphSymbol *string `json:"glyphSymbol,omitempty"`
	}, 1)
	tab.Lists = map[string]List{"cl": cl}
	if got := newRenderer(tab, true, false).document(tab.content(), false); got != "- [x] b\n" {
		t.Fatalf("%q", got)
	}
}

func TestInsertDriveImageKeysAndSharedDrives(t *testing.T) {
	env, log := setup(t, sampleDoc())
	env.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		f := map[string]any{"id": r.Param("id"), "name": "pic.png", "mimeType": "image/png"}
		switch r.Param("id") {
		case "key1":
			if r.Headers[gapi.ResourceKeyHeader] != "key1/0-abc" {
				t.Errorf("resource key header %v", r.Headers)
			}
			f["permissions"] = []map[string]any{{"type": "anyone"}}
		case "meta1":
			f["resourceKey"], f["permissions"] = "0-meta", []map[string]any{{"type": "anyone"}}
		default: // shared drive items: files.get leaves permissions out
			f["driveId"] = "drv1"
		}
		return f
	})
	env.Fake.On("GET", gapi.Drive, "/files/{id}/permissions", func(r *gapitest.Req) any {
		switch r.Param("id") {
		case "sdPrivate":
			return map[string]any{"permissions": []map[string]any{{"type": "user"}, {"type": "domain"}}}
		case "sdPublic":
			return map[string]any{"permissions": []map[string]any{{"type": "user"}, {"type": "anyone"}}}
		}
		return gapitest.Error(403, "insufficientFilePermissions", "The user does not have sufficient permissions")
	})
	uri := func(i int) string {
		var m map[string]any
		reqs := log.body(i)["requests"].([]any)
		m = reqs[0].(map[string]any)["insertInlineImage"].(map[string]any)
		return m["uri"].(string)
	}
	env.CallJSON("insert_doc_image", map[string]any{"document_id": "doc1", "image_source": "https://drive.google.com/file/d/key1/view?usp=sharing&resourcekey=0-abc", "index": 1}, nil)
	if u := uri(0); u != "https://drive.google.com/uc?export=view&id=key1&resourcekey=0-abc" {
		t.Fatal(u)
	}
	env.CallJSON("insert_doc_image", map[string]any{"document_id": "doc1", "image_source": "meta1", "index": 1}, nil)
	if u := uri(1); u != "https://drive.google.com/uc?export=view&id=meta1&resourcekey=0-meta" {
		t.Fatal(u)
	}
	if msg := env.CallErr("insert_doc_image", map[string]any{"document_id": "doc1", "image_source": "sdPrivate", "index": 1}); !strings.Contains(msg, "not shared publicly") {
		t.Fatal(msg)
	}
	env.CallJSON("insert_doc_image", map[string]any{"document_id": "doc1", "image_source": "sdPublic", "index": 1}, nil)
	var out map[string]any
	env.CallJSON("insert_doc_image", map[string]any{"document_id": "doc1", "image_source": "sdHidden", "index": 1}, &out)
	if log.n() != 4 || out["note"] == nil {
		t.Fatalf("%d edits, %v", log.n(), out)
	}
}

func TestMarkdownEscapesLiteralSyntax(t *testing.T) {
	code := TextStyle{WeightedFontFamily: &FontFamily{FontFamily: "Courier New"}}
	b := newBody().para("# not a heading").para("- not a list").para("1. not numbered").para("> not a quote").para("```").
		para("| a | b |").para("***").para("a*b*c snake_case _x_ [y] ~z~ <tag> C:\\dir").heading(2, "Issue #").
		paragraph("NORMAL_TEXT", nil, run{"*code*", code})
	tab := b.tab()
	md := newRenderer(tab, true, false).document(tab.content(), false)
	want := "\\# not a heading\n\n\\- not a list\n\n1\\. not numbered\n\n\\> not a quote\n\n\\`\\`\\`\n\n\\| a | b |\n\n\\*\\*\\*\n\n" +
		"a\\*b\\*c snake_case \\_x\\_ \\[y\\] \\~z\\~ \\<tag> C:\\\\dir\n\n## Issue \\#\n\n`*code*`\n"
	if md != want {
		t.Fatalf("got:\n%s\nwant:\n%s", md, want)
	}
	// Reading the Markdown back gives the literal text, not structure.
	r := js(markdownRequests(md, "", 1))
	for _, w := range []string{`"text":"# not a heading\n"`, `"text":"- not a list\n"`, `"text":"1. not numbered\n"`, `"text":"\u003e not a quote\n"`,
		"\"text\":\"```\\n\"", `"text":"| a | b |\n"`, `"text":"***\n"`, `"text":"a*b*c snake_case _x_ [y] ~z~ \u003ctag\u003e C:\\dir\n"`, `"text":"Issue #\n"`} {
		if !strings.Contains(r, w) {
			t.Fatalf("missing %s in %s", w, r)
		}
	}
	if strings.Contains(r, "createParagraphBullets") || strings.Contains(r, "HEADING_1") || strings.Contains(r, `"italic"`) {
		t.Fatalf("literal text parsed as structure: %s", r)
	}
	// Readable text stays verbatim (it is quoted back as find_text and anchors).
	if plain := newRenderer(tab, false, false).document(tab.content(), false); !strings.HasPrefix(plain, "# not a heading\n\n- not a list\n") {
		t.Fatalf("%q", plain)
	}
	// Comment anchors still find escaped text.
	if got := commentsInline("see a\\*b", []mdComment{{Author: "A", Content: "c", Anchor: "a*b"}}); !strings.Contains(got, "a\\*b[^c1]") {
		t.Fatalf("%q", got)
	}
}

func TestStructuralToolsAreDestructive(t *testing.T) {
	env := wstest.New(t)
	env.Register(New(env.Deps))
	for _, name := range []string{"update_paragraph_style", "insert_doc_elements"} {
		if !env.Tool(name).Annotations.DestructiveHint {
			t.Errorf("%s should be marked destructive", name)
		}
	}
}

func mustJSONArg(t *testing.T, s string) (a ws.JSONArg) {
	t.Helper()
	if err := a.UnmarshalJSON([]byte(s)); err != nil {
		t.Fatal(err)
	}
	return a
}

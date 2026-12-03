package docs

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
)

// Regression tests: Google Docs refuses tables and inline images in a
// footnote (headers and footers take them), so those insertions are refused
// before anything is sent; and verbatim text in Markdown link and image
// syntax (chip names, rich link titles, image alt text) is escaped.

// footnoteDoc is sampleDoc with a footnote kix.fn1 (and the header kix.h1).
func footnoteDoc() *Document {
	t := sampleTab()
	t.Footnotes = map[string]Segment{"kix.fn1": {FootnoteID: "kix.fn1", Content: newBody().para("A note").content[1:]}}
	return oneTabDoc("doc1", "Notes", t)
}

func TestFootnoteRefusesTablesAndImages(t *testing.T) {
	env, log := setup(t, footnoteDoc())
	batch := func(ops ...map[string]any) map[string]any {
		return map[string]any{"document_id": "doc1", "operations": ops}
	}
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{batch(map[string]any{"type": "insert_table", "rows": 2, "columns": 2, "end_of_segment": true, "segment_id": "kix.fn1"}),
			`operation 1 (insert_table): segment_id "kix.fn1" is a footnote, and Google Docs cannot insert tables into a footnote`},
		{batch(map[string]any{"type": "insert_text", "index": 1, "text": "x", "segment_id": "kix.fn1"},
			map[string]any{"type": "insert_image", "index": 1, "image_uri": "https://x.test/a.png", "segment_id": "kix.fn1"}),
			`operation 2 (insert_image): segment_id "kix.fn1" is a footnote, and Google Docs cannot insert images`},
		{batch(map[string]any{"type": "insert_table", "rows": 1, "columns": 1, "index": 1, "segment_id": "kix.nope"}),
			`operation 1 (insert_table): segment "kix.nope" not found`},
		// anchored: checked against the document read for the anchor
		{batch(map[string]any{"type": "insert_table", "rows": 1, "columns": 1, "anchor_text": "note", "segment_id": "kix.fn1"}),
			"cannot insert tables into a footnote"},
		{map[string]any{"document_id": "doc1", "requests": []any{
			map[string]any{"insertInlineImage": map[string]any{"uri": "https://x.test/a.png", "endOfSegmentLocation": map[string]any{"segmentId": "kix.fn1"}}}}},
			`requests[0] (insertInlineImage): segment_id "kix.fn1" is a footnote`},
		{map[string]any{"document_id": "doc1", "image_source": "https://x.test/a.png", "index": 1, "segment_id": "kix.fn1"},
			"cannot insert images into a footnote"},
	} {
		tool := "batch_update_doc"
		if _, ok := c.args["image_source"]; ok {
			tool = "insert_doc_image"
		}
		if msg := env.CallErr(tool, c.args); !strings.Contains(msg, c.want) {
			t.Fatalf("%s %v: want %q, got %q", tool, c.args, c.want, msg)
		}
	}
	if log.n() != 0 {
		t.Fatalf("a footnote insertion was sent: %s", log.reqs(0))
	}
	// Only the segments are read for the check (no body content).
	for _, r := range env.Fake.Find("GET", gapi.Docs, "/documents/") {
		if f := r.Query.Get("fields"); f != segmentFields && f != structureFields {
			t.Fatalf("documents.get fields %q", f)
		}
	}

	// Headers take tables and images; footnotes take text and person chips.
	env.CallJSON("batch_update_doc", batch(
		map[string]any{"type": "insert_table", "rows": 1, "columns": 2, "end_of_segment": true, "segment_id": "kix.h1"},
		map[string]any{"type": "insert_person", "index": 1, "email": "a@example.com", "segment_id": "kix.fn1"}), nil)
	if r := log.reqs(0); !strings.Contains(r, `"endOfSegmentLocation":{"segmentId":"kix.h1"}`) || !strings.Contains(r, `"insertPerson"`) {
		t.Fatalf("header table %s", r)
	}
	env.CallJSON("insert_doc_image", map[string]any{"document_id": "doc1", "image_source": "https://x.test/a.png", "end_of_segment": true, "segment_id": "kix.h1"}, nil)
	if r := log.reqs(1); !strings.Contains(r, `"segmentId":"kix.h1"`) {
		t.Fatalf("header image %s", r)
	}
	// No segment: no extra read.
	reads := len(env.Fake.Find("GET", gapi.Docs, "/documents/"))
	env.CallJSON("batch_update_doc", batch(map[string]any{"type": "insert_table", "rows": 1, "columns": 1, "end_of_segment": true}), nil)
	if n := len(env.Fake.Find("GET", gapi.Docs, "/documents/")); n != reads {
		t.Fatalf("body insertion read the document (%d reads)", n-reads)
	}

	// The body-only tools refuse segment_id instead of ignoring it.
	if msg := env.CallErr("insert_doc_elements", map[string]any{"document_id": "doc1", "element_type": "table", "rows": 1, "columns": 1,
		"end_of_segment": true, "segment_id": "kix.fn1"}); !strings.Contains(msg, "does not take segment_id") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("create_table_with_data", map[string]any{"document_id": "doc1", "table_data": [][]string{{"a"}},
		"segment_id": "kix.h1"}); !strings.Contains(msg, "does not take segment_id") {
		t.Fatal(msg)
	}
	if log.n() != 3 {
		t.Fatalf("%d batches sent", log.n())
	}
}

// element decodes a paragraph element written as Docs API JSON.
func element(t *testing.T, js string) ParagraphElement {
	t.Helper()
	var pe ParagraphElement
	if err := json.Unmarshal([]byte(js), &pe); err != nil {
		t.Fatal(err)
	}
	return pe
}

func TestMarkdownEscapesChipsAndImageLabels(t *testing.T) {
	b := newBody().paragraph("NORMAL_TEXT", nil,
		element(t, `{"person":{"personProperties":{"name":"Ana [TA]","email":"ana@example.com"}}}`), " ",
		element(t, `{"person":{"personProperties":{"name":"*Bob*"}}}`), " ",
		element(t, `{"richLink":{"richLinkProperties":{"title":"Spec] v2 (draft)","uri":"https://x.test/a (b)"}}}`), " ",
		element(t, `{"richLink":{"richLinkProperties":{"uri":"https://x.test/p_q"}}}`), " ",
		element(t, `{"richLink":{"richLinkProperties":{"title":"[only] `+"`title`"+`"}}}`), " ",
		element(t, `{"dateElement":{"dateElementProperties":{"displayText":"*today*"}}}`), " ",
		element(t, `{"inlineObjectElement":{"inlineObjectId":"img1"}}`), " ",
		element(t, `{"inlineObjectElement":{"inlineObjectId":"img2"}}`), " ",
		run{"back", TextStyle{Link: &Link{URL: `https://x.test/a\b`}}})
	tab := b.tab()
	var img1, img2 InlineObject
	if err := json.Unmarshal([]byte(`{"inlineObjectProperties":{"embeddedObject":{"title":"Chart ]1[\n\nsecond line","imageProperties":{"contentUri":"https://lh3.test/x)y"}}}}`), &img1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"inlineObjectProperties":{"embeddedObject":{"description":"alt ] text"}}}`), &img2); err != nil {
		t.Fatal(err)
	}
	tab.InlineObjects = map[string]InlineObject{"img1": img1, "img2": img2}
	p := b.content[1].Paragraph

	md := newRenderer(tab, true, false).inline(p, false)
	want := `[Ana \[TA\]](mailto:ana@example.com) \*Bob\* [Spec\] v2 (draft)](<https://x.test/a%20(b)>) [https://x.test/p_q](https://x.test/p_q) ` +
		`\[only\] \` + "`" + `title\` + "`" + ` \*today\* ![Chart \]1\[ second line](<https://lh3.test/x)y>) [Image: alt \] text] [back](<https://x.test/a\\b>)`
	if md != want {
		t.Fatalf("markdown\n got %s\nwant %s", md, want)
	}
	// Readable (plain) text stays verbatim.
	plain := newRenderer(tab, false, false).inline(p, false)
	wantPlain := "Ana [TA] <ana@example.com> *Bob* Spec] v2 (draft) (https://x.test/a (b)) https://x.test/p_q [only] `title` *today* " +
		"[Image: Chart ]1[\n\nsecond line] [Image: alt ] text] back (https://x.test/a\\b)"
	if plain != wantPlain {
		t.Fatalf("plain\n got %q\nwant %q", plain, wantPlain)
	}
}

func TestMarkdownDestinations(t *testing.T) {
	for in, want := range map[string]string{
		"https://x.test/a":        "https://x.test/a",
		"https://x.test/a b":      "<https://x.test/a%20b>",
		"https://x.test/(a":       "<https://x.test/(a>",
		`https://x.test/a\b`:      `<https://x.test/a\\b>`,
		"https://x.test/<a>":      "<https://x.test/%3Ca%3E>",
		"https://x.test/a\r\nb\t": "<https://x.test/a%0D%0Ab%09>",
		"":                        "<>",
	} {
		if got := mdDest(in); got != want {
			t.Fatalf("mdDest(%q) = %q, want %q", in, got, want)
		}
	}
	if got := mdLabel("a ]\n\n[b `c` \\"); got != `a \] \[b \`+"`"+`c\`+"`"+` \\` {
		t.Fatalf("mdLabel %q", got)
	}
}

package docs

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

// batchLog records documents.batchUpdate bodies; reply, when set, answers them.
type batchLog struct {
	mu     sync.Mutex
	bodies []map[string]any
	reply  func(body map[string]any) any
}

func (l *batchLog) n() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.bodies)
}

func (l *batchLog) reqs(i int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return js(l.bodies[i]["requests"])
}

func (l *batchLog) body(i int) map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.bodies[i]
}

// setup serves doc for documents.get and records batchUpdate calls.
func setup(t *testing.T, doc *Document, opts ...wstest.Option) (*wstest.Env, *batchLog) {
	t.Helper()
	env := wstest.New(t, opts...)
	log := &batchLog{}
	env.Fake.On("GET", gapi.Docs, "/documents/{id}", func(r *gapitest.Req) any {
		if r.Query.Get("includeTabsContent") != "true" {
			t.Errorf("documents.get without includeTabsContent: %s", r)
		}
		return asJSON(doc)
	})
	env.Fake.On("POST", gapi.Docs, "/documents/{call}", func(r *gapitest.Req) any {
		if !strings.HasSuffix(r.Param("call"), ":batchUpdate") {
			t.Errorf("unexpected path %s", r.Path)
		}
		b := r.BodyMap()
		log.mu.Lock()
		log.bodies = append(log.bodies, b)
		reply := log.reply
		log.mu.Unlock()
		if reply != nil {
			return reply(b)
		}
		n := len(b["requests"].([]any))
		replies := make([]map[string]any, n)
		for i := range replies {
			replies[i] = map[string]any{}
		}
		return map[string]any{"documentId": strings.TrimSuffix(r.Param("call"), ":batchUpdate"), "replies": replies,
			"writeControl": map[string]any{"requiredRevisionId": "rev-2"}}
	})
	env.Register(New(env.Deps))
	return env, log
}

func sampleDoc() *Document { return oneTabDoc("doc1", "Notes", sampleTab()) }

func metaAndText(t *testing.T, res mcp.ToolResult) (map[string]any, string) {
	t.Helper()
	var meta map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].Text), &meta); err != nil {
		t.Fatal(err)
	}
	text := ""
	if len(res.Content) > 1 {
		text = res.Content[1].Text
	}
	return meta, text
}

func driveDocFile(env *wstest.Env) {
	env.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		return map[string]any{"id": r.Param("id"), "name": "Notes", "mimeType": ws.MimeDoc, "modifiedTime": "2026-10-01T00:00:00Z",
			"webViewLink": "https://docs.google.com/document/d/" + r.Param("id") + "/edit"}
	})
}

func TestGetDocContent(t *testing.T) {
	env, _ := setup(t, sampleDoc())
	driveDocFile(env)
	res := env.CallJSON("get_doc_content", map[string]any{"document_id": "https://docs.google.com/document/d/doc1/edit?tab=t.0"}, nil)
	if calls := env.Fake.Calls(); len(calls) != 1 {
		t.Fatalf("want one round trip (batched), got %v", calls)
	}
	meta, text := metaAndText(t, res)
	if meta["title"] != "Notes" || meta["revision_id"] != "rev-1" || meta["format"] != "readable" || meta["modified_time"] == nil || meta["notice"] != nil {
		t.Fatalf("meta %v", meta)
	}
	if !strings.HasPrefix(text, "# Plan\n\nRead chapter 3 and notes (https://example.com/n).") || !strings.Contains(text, "--- Header (kix.h1) ---") {
		t.Fatalf("text %q", text)
	}

	res = env.CallJSON("get_doc_content", map[string]any{"document_id": "doc1", "heading": "details"}, nil)
	meta, text = metaAndText(t, res)
	if text != "## Details\n\nBody text\n\n| Name | Grade |\n| Ana | A |\n" || js(meta["section"]) != `{"end_index":101,"heading":"Details","start_index":58}` {
		t.Fatalf("section %v %q", meta, text)
	}

	res = env.CallJSON("get_doc_content", map[string]any{"document_id": "doc1", "index_aligned": true, "offset": 5, "max_chars": 1000}, nil)
	meta, text = metaAndText(t, res)
	if !strings.HasPrefix(text, "Read chapter 3") || meta["first_index"] != 1.0 || meta["offset"] != 5.0 || meta["format"] != "index_aligned" {
		t.Fatalf("aligned %v %q", meta, text)
	}

	if msg := env.CallErr("get_doc_content", map[string]any{"document_id": "doc1", "heading": "Nope"}); !strings.Contains(msg, "no heading matching") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("get_doc_content", map[string]any{"document_id": "doc1", "suggestions_view_mode": "ALL"}); !strings.Contains(msg, "suggestions_view_mode must be one of") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("get_doc_content", map[string]any{"document_id": "doc1", "tab_id": "t.9"}); !strings.Contains(msg, `tab "t.9" not found`) {
		t.Fatal(msg)
	}
}

func TestGetDocContentTabs(t *testing.T) {
	doc := &Document{DocumentID: "doc2", Title: "Tabs", Tabs: []Tab{
		{TabProperties: TabProperties{TabID: "t.0", Title: "Intro"}, DocumentTab: newBody().para("first").tab()},
		{TabProperties: TabProperties{TabID: "t.1", Title: "Two"}, DocumentTab: newBody().heading(1, "H").para("second").tab()},
	}}
	env, _ := setup(t, doc)
	driveDocFile(env)
	meta, text := metaAndText(t, env.CallJSON("get_doc_content", map[string]any{"document_id": "doc2"}, nil))
	if !strings.Contains(text, "=== Tab: Intro (tab_id: t.0) ===\n\nfirst") || !strings.Contains(text, "=== Tab: Two (tab_id: t.1) ===\n\n# H") || len(meta["tabs"].([]any)) != 2 {
		t.Fatalf("%v %q", meta, text)
	}
	meta, text = metaAndText(t, env.CallJSON("get_doc_content", map[string]any{"document_id": "https://docs.google.com/document/d/doc2/edit?tab=t.1"}, nil))
	if text != "# H\n\nsecond\n" || meta["tab_id"] != "t.1" || !strings.Contains(meta["notice"].(string), `pass tab_id ""`) {
		t.Fatalf("%v %q", meta, text)
	}
	// an explicit empty tab_id reads every tab even when the URL names one
	_, text = metaAndText(t, env.CallJSON("get_doc_content", map[string]any{"document_id": "https://docs.google.com/document/d/doc2/edit?tab=t.1", "tab_id": ""}, nil))
	if !strings.Contains(text, "first") || !strings.Contains(text, "second") {
		t.Fatalf("%q", text)
	}
	if msg := env.CallErr("get_doc_content", map[string]any{"document_id": "doc2", "heading": "H"}); !strings.Contains(msg, "give tab_id with heading") {
		t.Fatal(msg)
	}
	_, text = metaAndText(t, env.CallJSON("get_doc_content", map[string]any{"document_id": "doc2", "index_aligned": true}, nil))
	if text != "\n--- TAB: Intro (ID: t.0) ---\nfirst\n\n--- TAB: Two (ID: t.1) ---\nH\nsecond\n" {
		t.Fatalf("%q", text)
	}
}

func TestGetDocContentDriveFile(t *testing.T) {
	env := wstest.New(t)
	env.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		if r.Download {
			if r.Query.Get("alt") != "media" {
				t.Errorf("download %s", r)
			}
			return gapitest.Bytes([]byte("Plain file text"), "text/plain", "notes.txt")
		}
		return map[string]any{"id": "f1", "name": "notes.txt", "mimeType": "text/plain", "size": "15"}
	})
	env.Fake.On("GET", gapi.Docs, "/documents/{id}", func(r *gapitest.Req) any {
		return gapitest.Error(400, "failedPrecondition", "This operation is not supported for this document")
	})
	env.Register(New(env.Deps))
	meta, text := metaAndText(t, env.CallJSON("get_doc_content", map[string]any{"document_id": "f1"}, nil))
	if text != "Plain file text" || meta["kind"] != "text" || meta["mime_type"] != "text/plain" {
		t.Fatalf("%v %q", meta, text)
	}
}

func TestCreateDoc(t *testing.T) {
	env, log := setup(t, sampleDoc())
	env.Fake.On("POST", gapi.Docs, "/documents", func(r *gapitest.Req) any {
		if r.BodyMap()["title"] != "Essay" {
			t.Errorf("create body %s", r.Body)
		}
		return map[string]any{"documentId": "new1", "title": "Essay"}
	})
	env.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		return map[string]any{"id": r.Param("id"), "parents": []string{"root0"}}
	})
	env.Fake.On("PATCH", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		if r.Param("id") != "new1" || r.Query.Get("addParents") != "fold1" || r.Query.Get("removeParents") != "root0" {
			t.Errorf("move %s", r)
		}
		return map[string]any{"id": "new1"}
	})
	var out map[string]any
	env.CallJSON("create_doc", map[string]any{"title": "Essay", "content": "# Intro\r\n\r\nSome *text*", "content_format": "markdown",
		"folder_id": "https://drive.google.com/drive/folders/fold1"}, &out)
	if out["document_id"] != "new1" || out["url"] != "https://docs.google.com/document/d/new1/edit" || out["folder_id"] != "fold1" {
		t.Fatalf("%v", out)
	}
	if r := log.reqs(0); !strings.Contains(r, `"text":"Intro\n"`) || !strings.Contains(r, `"HEADING_1"`) || !strings.Contains(r, `{"italic":true}`) {
		t.Fatalf("requests %s", r)
	}
	env.CallJSON("create_doc", map[string]any{"title": "Essay", "content": "a *b*"}, nil)
	if r := log.reqs(1); r != `[{"insertText":{"location":{"index":1},"text":"a *b*"}}]` {
		t.Fatalf("plain %s", r)
	}
	if msg := env.CallErr("create_doc", map[string]any{"title": " "}); !strings.Contains(msg, "title is required") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("create_doc", map[string]any{"title": "x", "content_format": "html"}); !strings.Contains(msg, "content_format must be one of") {
		t.Fatal(msg)
	}
}

func TestModifyDocText(t *testing.T) {
	env, log := setup(t, sampleDoc())
	var out map[string]any
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "doc1", "start_index": 0, "text": "Hi😀", "bold": true, "text_color": "#00FF00"}, &out)
	if r := log.reqs(0); r != `[{"insertText":{"location":{"index":1},"text":"Hi😀"}},{"updateTextStyle":{"fields":"bold,foregroundColor","range":{"endIndex":5,"startIndex":1},"textStyle":{"bold":true,"foregroundColor":{"color":{"rgbColor":{"blue":0,"green":1,"red":0}}}}}}]` {
		t.Fatalf("insert+format %s", r)
	}
	if js(out["inserted_range"]) != `{"end_index":5,"start_index":1}` {
		t.Fatalf("%v", out)
	}
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "doc1", "start_index": 6, "end_index": 10, "text": "Skim", "tab_id": "t.0"}, nil)
	if r := log.reqs(1); r != `[{"deleteContentRange":{"range":{"endIndex":10,"startIndex":6,"tabId":"t.0"}}},{"insertText":{"location":{"index":6,"tabId":"t.0"},"text":"Skim"}}]` {
		t.Fatalf("replace %s", r)
	}
	before := len(env.Fake.Find("GET", gapi.Docs, "/documents"))
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "doc1", "end_of_segment": true, "text": "\nThe end", "segment_id": "kix.h1"}, nil)
	if r := log.reqs(2); r != `[{"insertText":{"endOfSegmentLocation":{"segmentId":"kix.h1"},"text":"\nThe end"}}]` {
		t.Fatalf("append %s", r)
	}
	if len(env.Fake.Find("GET", gapi.Docs, "/documents")) != before {
		t.Fatal("a plain append should not read the document")
	}
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "doc1", "end_of_segment": true, "text": "PS", "italic": true}, nil)
	if r := log.reqs(3); r != `[{"insertText":{"location":{"index":110},"text":"PS"}},{"updateTextStyle":{"fields":"italic","range":{"endIndex":112,"startIndex":110},"textStyle":{"italic":true}}}]` {
		t.Fatalf("append+format %s", r)
	}
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "doc1", "start_index": 11, "end_index": 20, "clear_link": true, "underline": false}, nil)
	if r := log.reqs(4); r != `[{"updateTextStyle":{"fields":"underline,link","range":{"endIndex":20,"startIndex":11},"textStyle":{"underline":false}}}]` {
		t.Fatalf("format %s", r)
	}
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "doc1", "heading": "Details", "text": "New **bold** text"}, &out)
	b := log.body(5)
	if js(b["writeControl"]) != `{"requiredRevisionId":"rev-1"}` || !strings.HasPrefix(log.reqs(5), `[{"deleteContentRange":{"range":{"endIndex":101,"startIndex":66}}},{"insertText":{"location":{"index":66},"text":"New bold text\n"}}`) {
		t.Fatalf("heading %s %v", log.reqs(5), b["writeControl"])
	}
	if out["operation"] != "replaced the section body" {
		t.Fatalf("%v", out)
	}
	env.CallJSON("modify_doc_text", map[string]any{"document_id": "doc1", "heading": "Plan", "heading_level": 1, "italic": true}, nil)
	if r := log.reqs(6); r != `[{"updateTextStyle":{"fields":"italic","range":{"endIndex":101,"startIndex":6},"textStyle":{"italic":true}}}]` {
		t.Fatalf("heading format %s", r)
	}

	for args, want := range map[string]map[string]any{
		"give text to insert":                 {"document_id": "doc1", "start_index": 1},
		"end_index is required":               {"document_id": "doc1", "start_index": 1, "bold": true},
		"cannot be combined with heading":     {"document_id": "doc1", "heading": "Plan", "start_index": 1, "text": "x"},
		"text is Markdown":                    {"document_id": "doc1", "heading": "Plan", "text": "x", "bold": true},
		"start_index is required":             {"document_id": "doc1", "text": "x"},
		"end_index must be greater":           {"document_id": "doc1", "start_index": 5, "end_index": 5, "bold": true},
		"font_weight requires font_family":    {"document_id": "doc1", "start_index": 1, "end_index": 3, "font_weight": 700},
		"end_of_segment cannot be combined":   {"document_id": "doc1", "end_of_segment": true, "start_index": 3, "text": "x"},
		"not a valid Google ID":               {"document_id": "a b", "text": "x", "start_index": 1},
		"heading_level must be between 1 and": {"document_id": "doc1", "heading": "Plan", "heading_level": 9, "bold": true},
	} {
		if msg := env.CallErr("modify_doc_text", want); !strings.Contains(msg, args) {
			t.Fatalf("want %q, got %q", args, msg)
		}
	}

	log.reply = func(map[string]any) any {
		return gapitest.Error(400, "badRequest", "Invalid requests[0].insertText: The segment with ID kix.zz was not found.")
	}
	if msg := env.CallErr("modify_doc_text", map[string]any{"document_id": "doc1", "start_index": 0, "text": "x", "segment_id": "kix.zz"}); !strings.Contains(msg, "never guess") || !strings.Contains(msg, "Google Docs returned HTTP 400") {
		t.Fatal(msg)
	}
	log.reply = func(map[string]any) any {
		return gapitest.Error(400, "badRequest", "Invalid requests[0].deleteContentRange: Index 500 must be less than the end index of the referenced segment, 111.")
	}
	if msg := env.CallErr("modify_doc_text", map[string]any{"document_id": "doc1", "start_index": 400, "end_index": 500, "text": "x"}); !strings.Contains(msg, "inspect_doc_structure") {
		t.Fatal(msg)
	}
}

func TestSearchAndListDocs(t *testing.T) {
	env := wstest.New(t)
	env.Fake.On("GET", gapi.Drive, "/files", func(r *gapitest.Req) any {
		q := r.Query.Get("q")
		switch {
		case strings.Contains(q, "in parents"):
			if q != "('fold1' in parents and mimeType = 'application/vnd.google-apps.document') and trashed = false" || r.Query.Get("pageSize") != "100" {
				t.Errorf("list %s", r)
			}
		case strings.Contains(q, "fullText"):
			if r.Query.Get("orderBy") != "" {
				t.Errorf("fullText search cannot be sorted: %s", r)
			}
		default:
			if q != "(mimeType = 'application/vnd.google-apps.document' and name contains 'Bob\\'s') and trashed = false" ||
				r.Query.Get("corpora") != "allDrives" || r.Query.Get("includeItemsFromAllDrives") != "true" || r.Query.Get("pageSize") != "10" {
				t.Errorf("search %s", r)
			}
		}
		return map[string]any{"files": []map[string]any{{"id": "d1", "name": "Bob's essay", "mimeType": ws.MimeDoc, "webViewLink": "https://docs.google.com/document/d/d1/edit"}},
			"nextPageToken": "p2"}
	})
	env.Register(New(env.Deps))
	var out struct {
		Documents []map[string]any `json:"documents"`
		Next      string           `json:"next_page_token"`
	}
	env.CallJSON("search_docs", map[string]any{"query": "Bob's"}, &out)
	if len(out.Documents) != 1 || out.Documents[0]["id"] != "d1" || out.Next != "p2" {
		t.Fatalf("%+v", out)
	}
	env.CallJSON("search_docs", map[string]any{"query": "photosynthesis", "search_content": true}, nil)
	env.CallJSON("list_docs_in_folder", map[string]any{"folder_id": "fold1"}, nil)
	if msg := env.CallErr("search_docs", map[string]any{"query": "x", "corpora": "everything"}); !strings.Contains(msg, "corpora must be one of") {
		t.Fatal(msg)
	}
}

func TestFindAndReplace(t *testing.T) {
	env, log := setup(t, sampleDoc())
	log.reply = func(map[string]any) any {
		return map[string]any{"replies": []map[string]any{{"replaceAllText": map[string]any{"occurrencesChanged": 3}}}}
	}
	var out map[string]any
	env.CallJSON("find_and_replace_doc", map[string]any{"document_id": "doc1", "find_text": "{{NAME}}", "replace_text": "", "tab_id": "t.0"}, &out)
	if out["occurrences_changed"] != 3.0 || log.reqs(0) != `[{"replaceAllText":{"containsText":{"matchCase":false,"text":"{{NAME}}"},"replaceText":"","tabsCriteria":{"tabIds":["t.0"]}}}]` {
		t.Fatalf("%v %s", out, log.reqs(0))
	}
	if msg := env.CallErr("find_and_replace_doc", map[string]any{"document_id": "doc1", "find_text": "x"}); !strings.Contains(msg, "replace_text is required") {
		t.Fatal(msg)
	}
}

func TestInsertDocElements(t *testing.T) {
	env, log := setup(t, sampleDoc())
	env.CallJSON("insert_doc_elements", map[string]any{"document_id": "doc1", "element_type": "table", "index": 0, "rows": 2, "columns": 3}, nil)
	if r := log.reqs(0); r != `[{"insertTable":{"columns":3,"location":{"index":1},"rows":2}}]` {
		t.Fatalf("table %s", r)
	}
	var out map[string]any
	env.CallJSON("insert_doc_elements", map[string]any{"document_id": "doc1", "element_type": "list", "end_of_segment": true, "text": "a\n\nb", "list_type": "ORDERED"}, &out)
	// The body ends in "End\n": a new paragraph is opened so "End" stays out of the list.
	if r := log.reqs(1); r != `[{"insertText":{"location":{"index":110},"text":"\na\nb"}},`+
		`{"updateParagraphStyle":{"fields":"namedStyleType","paragraphStyle":{"namedStyleType":"NORMAL_TEXT"},"range":{"endIndex":114,"startIndex":111}}},`+
		`{"updateTextStyle":{"fields":"bold,italic,underline,strikethrough,smallCaps,baselineOffset,link,weightedFontFamily,fontSize,foregroundColor,backgroundColor","range":{"endIndex":114,"startIndex":111},"textStyle":{}}},`+
		`{"createParagraphBullets":{"bulletPreset":"NUMBERED_DECIMAL_ALPHA_ROMAN","range":{"endIndex":114,"startIndex":111}}}]` {
		t.Fatalf("list %s", r)
	}
	if out["list_start_index"] != 111.0 || js(log.body(1)["writeControl"]) != `{"requiredRevisionId":"rev-1"}` {
		t.Fatalf("%v %v", out, log.body(1)["writeControl"])
	}
	env.CallJSON("insert_doc_elements", map[string]any{"document_id": "doc1", "element_type": "page_break", "end_of_segment": true}, nil)
	if r := log.reqs(2); r != `[{"insertPageBreak":{"endOfSegmentLocation":{}}}]` {
		t.Fatalf("page break %s", r)
	}
	env.CallJSON("insert_doc_elements", map[string]any{"document_id": "doc1", "element_type": "horizontal_rule", "index": 32}, nil)
	if r := log.reqs(3); !strings.HasPrefix(r, `[{"insertText":{"location":{"index":32},"text":"\n"}},{"updateParagraphStyle":`) || !strings.Contains(r, `"range":{"endIndex":33,"startIndex":32}`) {
		t.Fatalf("rule at paragraph start %s", r)
	}
	env.CallJSON("insert_doc_elements", map[string]any{"document_id": "doc1", "element_type": "horizontal_rule", "index": 34}, nil)
	if r := log.reqs(4); !strings.HasPrefix(r, `[{"insertText":{"location":{"index":34},"text":"\n\n"}}`) || !strings.Contains(r, `"range":{"endIndex":36,"startIndex":35}`) {
		t.Fatalf("rule mid paragraph %s", r)
	}
	if msg := env.CallErr("insert_doc_elements", map[string]any{"document_id": "doc1", "element_type": "table", "index": 1}); !strings.Contains(msg, "rows (1-1000) and columns") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("insert_doc_elements", map[string]any{"document_id": "doc1", "element_type": "list", "index": 1, "end_of_segment": true}); !strings.Contains(msg, "exactly one of index") {
		t.Fatal(msg)
	}
}

func TestUpdateParagraphStyle(t *testing.T) {
	env, log := setup(t, sampleDoc())
	env.CallJSON("update_paragraph_style", map[string]any{"document_id": "doc1", "start_index": 0, "end_index": 6, "heading_level": 2, "alignment": "CENTER"}, nil)
	if r := log.reqs(0); r != `[{"updateParagraphStyle":{"fields":"namedStyleType,alignment","paragraphStyle":{"alignment":"CENTER","namedStyleType":"HEADING_2"},"range":{"endIndex":6,"startIndex":1}}}]` {
		t.Fatalf("%s", r)
	}
	var out map[string]any
	env.CallJSON("update_paragraph_style", map[string]any{"document_id": "doc1", "start_index": 32, "end_index": 45, "list_type": "unordered", "list_nesting_level": 1}, &out)
	if r := log.reqs(1); r != `[{"insertText":{"location":{"index":32},"text":"\t"}},{"insertText":{"location":{"index":40},"text":"\t"}},{"createParagraphBullets":{"bulletPreset":"BULLET_DISC_CIRCLE_SQUARE","range":{"endIndex":47,"startIndex":32}}}]` {
		t.Fatalf("nested list %s", r)
	}
	env.CallJSON("update_paragraph_style", map[string]any{"document_id": "doc1", "start_index": 32, "end_index": 45, "list_type": "NONE"}, nil)
	if r := log.reqs(2); r != `[{"deleteParagraphBullets":{"range":{"endIndex":45,"startIndex":32}}}]` {
		t.Fatalf("remove %s", r)
	}
	for want, args := range map[string]map[string]any{
		"needs list_type":          {"document_id": "doc1", "start_index": 1, "end_index": 5, "list_nesting_level": 1},
		"nothing to change":        {"document_id": "doc1", "start_index": 1, "end_index": 5},
		"end_index must be":        {"document_id": "doc1", "start_index": 5, "end_index": 2, "alignment": "CENTER"},
		"alignment must be":        {"document_id": "doc1", "start_index": 1, "end_index": 5, "alignment": "MIDDLE"},
		"bullet_preset needs":      {"document_id": "doc1", "start_index": 1, "end_index": 5, "bullet_preset": "BULLET_CHECKBOX"},
		"named_style_type must be": {"document_id": "doc1", "start_index": 1, "end_index": 5, "named_style_type": "HEADING_9"},
	} {
		if msg := env.CallErr("update_paragraph_style", args); !strings.Contains(msg, want) {
			t.Fatalf("want %q got %q", want, msg)
		}
	}
}

func TestGetDocAsMarkdown(t *testing.T) {
	env, _ := setup(t, sampleDoc())
	env.Fake.On("GET", gapi.Drive, "/files/{id}/comments", func(r *gapitest.Req) any {
		return map[string]any{"comments": []map[string]any{
			{"id": "c1", "content": "Which pages?", "author": map[string]any{"displayName": "Ana"}, "quotedFileContent": map[string]any{"value": "chapter 3"},
				"replies": []map[string]any{{"id": "r1", "content": "1-20", "author": map[string]any{"displayName": "Bo"}}}},
			{"id": "c2", "content": "Overall good", "author": map[string]any{"displayName": "Cy"}},
		}}
	})
	meta, md := metaAndText(t, env.CallJSON("get_doc_as_markdown", map[string]any{"document_id": "doc1"}, nil))
	for _, want := range []string{"Read **chapter 3[^c1]** and [notes](https://example.com/n).", "[^c1]: **Ana**: Which pages?\n    - **Bo**: 1-20", "## Comments\n\n- **Cy**: Overall good"} {
		if !strings.Contains(md, want) {
			t.Fatalf("missing %q in\n%s", want, md)
		}
	}
	if meta["comment_count"] != 2.0 {
		t.Fatalf("%v", meta)
	}
	_, md = metaAndText(t, env.CallJSON("get_doc_as_markdown", map[string]any{"document_id": "doc1", "heading": "Other", "comment_mode": "appendix"}, nil))
	if !strings.HasPrefix(md, "# Other\n\nEnd\n\n## Comments (entire document)") {
		t.Fatalf("%s", md)
	}
	before := len(env.Fake.Find("GET", gapi.Drive, "/files/doc1/comments"))
	env.CallJSON("get_doc_as_markdown", map[string]any{"document_id": "doc1", "include_comments": false}, nil)
	if len(env.Fake.Find("GET", gapi.Drive, "/files/doc1/comments")) != before {
		t.Fatal("comments fetched although include_comments=false")
	}
	if msg := env.CallErr("get_doc_as_markdown", map[string]any{"document_id": "doc1", "comment_mode": "footer"}); !strings.Contains(msg, "comment_mode must be one of") {
		t.Fatal(msg)
	}
}

func TestExportDocToPDF(t *testing.T) {
	env := wstest.New(t)
	env.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		return map[string]any{"id": r.Param("id"), "name": "Essay", "mimeType": ws.MimeDoc, "webViewLink": "https://docs.google.com/document/d/doc1/edit"}
	})
	env.Fake.On("GET", gapi.Drive, "/files/{id}/export", func(r *gapitest.Req) any {
		if !r.Download || r.Query.Get("mimeType") != "application/pdf" {
			t.Errorf("export %s", r)
		}
		return gapitest.Bytes([]byte("%PDF-1.7 fake"), "application/pdf", "")
	})
	env.Fake.On("POST", gapi.DriveUpload, "/files", func(r *gapitest.Req) any {
		b := r.BodyMap()
		if b["name"] != "Final.pdf" || js(b["parents"]) != `["fold1"]` || string(r.MediaBytes()) != "%PDF-1.7 fake" || r.Media.MimeType != "application/pdf" {
			t.Errorf("upload %s %s", r, r.Body)
		}
		return map[string]any{"id": "pdf1", "name": "Final.pdf", "webViewLink": "https://drive.google.com/file/d/pdf1/view", "parents": []string{"fold1"}}
	})
	env.Register(New(env.Deps))
	var out map[string]any
	env.CallJSON("export_doc_to_pdf", map[string]any{"document_id": "doc1", "pdf_filename": "Final", "folder_id": "fold1"}, &out)
	if out["pdf_file_id"] != "pdf1" || out["size_bytes"] != 13.0 || out["folder_id"] != "fold1" || out["url"] == nil {
		t.Fatalf("%v", out)
	}
}

func TestInsertDocImage(t *testing.T) {
	env, log := setup(t, sampleDoc())
	env.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		perm := "user"
		if r.Param("id") == "pub1" {
			perm = "anyone"
		}
		return map[string]any{"id": r.Param("id"), "name": "photo.png", "mimeType": "image/png", "permissions": []map[string]any{{"type": perm}}}
	})
	log.reply = func(map[string]any) any {
		return map[string]any{"replies": []map[string]any{{"insertInlineImage": map[string]any{"objectId": "kix.img1"}}}}
	}
	var out map[string]any
	env.CallJSON("insert_doc_image", map[string]any{"document_id": "doc1", "image_source": "https://example.com/a.png", "index": 0, "width": 200}, &out)
	if r := log.reqs(0); r != `[{"insertInlineImage":{"location":{"index":1},"objectSize":{"width":{"magnitude":200,"unit":"PT"}},"uri":"https://example.com/a.png"}}]` {
		t.Fatalf("%s", r)
	}
	if out["object_id"] != "kix.img1" {
		t.Fatalf("%v", out)
	}
	env.CallJSON("insert_doc_image", map[string]any{"document_id": "doc1", "image_source": "https://drive.google.com/file/d/pub1/view", "end_of_segment": true}, nil)
	if r := strings.ReplaceAll(log.reqs(1), `\u0026`, "&"); r != `[{"insertInlineImage":{"endOfSegmentLocation":{},"uri":"https://drive.google.com/uc?export=view&id=pub1"}}]` {
		t.Fatalf("%s", r)
	}
	if msg := env.CallErr("insert_doc_image", map[string]any{"document_id": "doc1", "image_source": "priv1", "index": 5}); !strings.Contains(msg, "not shared publicly") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("insert_doc_image", map[string]any{"document_id": "doc1", "image_source": "http://example.com/a.png", "index": 5}); !strings.Contains(msg, "https://") {
		t.Fatal(msg)
	}
}

func TestUpdateHeadersFooters(t *testing.T) {
	env, log := setup(t, sampleDoc())
	var out map[string]any
	env.CallJSON("update_doc_headers_footers", map[string]any{"document_id": "doc1", "section_type": "header", "content": "Period 3"}, &out)
	if r := log.reqs(0); r != `[{"deleteContentRange":{"range":{"endIndex":7,"segmentId":"kix.h1","startIndex":0}}},{"insertText":{"location":{"index":0,"segmentId":"kix.h1"},"text":"Period 3"}}]` {
		t.Fatalf("%s", r)
	}
	if out["segment_id"] != "kix.h1" || out["created"] != false {
		t.Fatalf("%v", out)
	}
	log.reply = func(b map[string]any) any {
		if strings.Contains(js(b), "createFooter") {
			return map[string]any{"replies": []map[string]any{{"createFooter": map[string]any{"footerId": "kix.f9"}}}}
		}
		return map[string]any{"replies": []map[string]any{{}}}
	}
	env.CallJSON("update_doc_headers_footers", map[string]any{"document_id": "doc1", "section_type": "footer", "content": "Page"}, &out)
	if log.reqs(1) != `[{"createFooter":{"type":"DEFAULT"}}]` || log.reqs(2) != `[{"insertText":{"endOfSegmentLocation":{"segmentId":"kix.f9"},"text":"Page"}}]` {
		t.Fatalf("%s %s", log.reqs(1), log.reqs(2))
	}
	if out["segment_id"] != "kix.f9" || out["created"] != true {
		t.Fatalf("%v", out)
	}
	if msg := env.CallErr("update_doc_headers_footers", map[string]any{"document_id": "doc1", "section_type": "footer", "content": "x", "header_footer_type": "FIRST_PAGE_ONLY"}); !strings.Contains(msg, "can only create default") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("update_doc_headers_footers", map[string]any{"document_id": "doc1", "section_type": "sidebar", "content": "x"}); !strings.Contains(msg, "section_type must be one of") {
		t.Fatal(msg)
	}
}

func TestBatchUpdateDoc(t *testing.T) {
	env, log := setup(t, sampleDoc())
	log.reply = func(b map[string]any) any {
		n := len(b["requests"].([]any))
		replies := make([]map[string]any, n)
		for i := range replies {
			replies[i] = map[string]any{}
		}
		replies[n-2] = map[string]any{"replaceAllText": map[string]any{"occurrencesChanged": 2}}
		replies[n-1] = map[string]any{"addDocumentTab": map[string]any{"tabProperties": map[string]any{"tabId": "t.new", "title": "Notes"}}}
		return map[string]any{"replies": replies, "writeControl": map[string]any{"requiredRevisionId": "rev-9"}}
	}
	var out map[string]any
	env.CallJSON("batch_update_doc", map[string]any{"document_id": "doc1", "required_revision_id": "rev-1",
		"operations": `[{"type":"insert_text","end_of_segment":true,"text":"More\n"},{"type":"format_text","start_index":1,"end_index":5,"italic":true},{"type":"find_replace","find_text":"a","replace_text":"b"}]`,
		"requests":   []map[string]any{{"addDocumentTab": map[string]any{"tabProperties": map[string]any{"title": "Notes"}}}}}, &out)
	r := log.reqs(0)
	if !strings.HasPrefix(r, `[{"insertText":{"endOfSegmentLocation":{},"text":"More\n"}},{"updateTextStyle":`) || !strings.HasSuffix(r, `{"addDocumentTab":{"tabProperties":{"title":"Notes"}}}]`) {
		t.Fatalf("%s", r)
	}
	if js(log.body(0)["writeControl"]) != `{"requiredRevisionId":"rev-1"}` {
		t.Fatal("revision guard")
	}
	if out["revision_id"] != "rev-9" || js(out["occurrences_changed"]) != `[2]` || js(out["created"]) != `[{"tab_id":"t.new","title":"Notes"}]` || out["operations_applied"] != 3.0 {
		t.Fatalf("%v", out)
	}

	log.reply = nil
	env.CallJSON("batch_update_doc", map[string]any{"document_id": "doc1", "operations": []map[string]any{
		{"type": "insert_text", "after_heading": "Details", "text": "Intro\n"},
		{"type": "insert_text", "anchor_text": "Body", "anchor_position": "before", "text": "My "},
	}}, nil)
	if r := log.reqs(1); r != `[{"insertText":{"location":{"index":66},"text":"My "}},{"insertText":{"location":{"index":66},"text":"Intro\n"}}]` {
		t.Fatalf("anchored %s", r)
	}
	if js(log.body(1)["writeControl"]) != `{"requiredRevisionId":"rev-1"}` {
		t.Fatal("anchored edits are guarded by the revision they were resolved against")
	}
	for want, args := range map[string]map[string]any{
		"cannot be mixed":           {"document_id": "doc1", "operations": []map[string]any{{"type": "insert_text", "after_heading": "Plan", "text": "x"}, {"type": "delete_text", "start_index": 1, "end_index": 2}}},
		`unknown field "bolt"`:      {"document_id": "doc1", "operations": []map[string]any{{"type": "format_text", "start_index": 1, "end_index": 2, "bolt": true}}},
		"operation 1 (delete_text)": {"document_id": "doc1", "operations": []map[string]any{{"type": "delete_text", "start_index": 1}}},
		"give operations":           {"document_id": "doc1"},
		"exactly one key":           {"document_id": "doc1", "requests": []map[string]any{{"insertText": map[string]any{}, "deleteContentRange": map[string]any{}}}},
		"was not found":             {"document_id": "doc1", "operations": []map[string]any{{"type": "insert_text", "anchor_text": "zzz", "text": "x"}}},
	} {
		if msg := env.CallErr("batch_update_doc", args); !strings.Contains(msg, want) {
			t.Fatalf("want %q got %q", want, msg)
		}
	}
}

func TestInspectAndDebugTable(t *testing.T) {
	env, _ := setup(t, sampleDoc())
	var out map[string]any
	env.CallJSON("inspect_doc_structure", map[string]any{"document_id": "doc1", "detailed": true, "preview_chars": 4}, &out)
	if out["total_length"] != 111.0 || out["append_index"] != 110.0 || out["revision_id"] != "rev-1" || len(out["elements"].([]any)) != 12 {
		t.Fatalf("%v", out)
	}
	if got := env.Fake.Last().Query.Get("fields"); got != structureFields {
		t.Fatalf("fields %q", got)
	}
	if el := out["elements"].([]any)[2].(map[string]any); el["text_preview"] != "Read\u2026" {
		t.Fatalf("%v", el)
	}
	var dbg struct {
		Rows, Columns int
		Cells         [][]map[string]any
	}
	env.CallJSON("debug_table_structure", map[string]any{"document_id": "doc1"}, &dbg)
	if dbg.Rows != 2 || dbg.Columns != 2 || dbg.Cells[0][0]["insertion_index"] != 79.0 || dbg.Cells[1][0]["content"] != "Ana" {
		t.Fatalf("%+v", dbg)
	}
	if msg := env.CallErr("debug_table_structure", map[string]any{"document_id": "doc1", "table_index": 3}); !strings.Contains(msg, "has 1 table(s)") {
		t.Fatal(msg)
	}
}

func TestCreateTableWithData(t *testing.T) {
	env, log := setup(t, sampleDoc())
	var out map[string]any
	env.CallJSON("create_table_with_data", map[string]any{"document_id": "doc1", "table_data": [][]any{{"Name", "Grade"}, {"Ana", 3}}, "header_rows": 1}, &out)
	want := `[{"insertTable":{"columns":2,"location":{"index":110},"rows":2}},` +
		`{"insertText":{"location":{"index":121},"text":"3"}},{"insertText":{"location":{"index":119},"text":"Ana"}},` +
		`{"insertText":{"location":{"index":116},"text":"Grade"}},{"updateTextStyle":{"fields":"bold","range":{"endIndex":121,"startIndex":116},"textStyle":{"bold":true}}},` +
		`{"insertText":{"location":{"index":114},"text":"Name"}},{"updateTextStyle":{"fields":"bold","range":{"endIndex":118,"startIndex":114},"textStyle":{"bold":true}}},` +
		`{"pinTableHeaderRows":{"pinnedHeaderRowsCount":1,"tableStartLocation":{"index":111}}}]`
	if r := log.reqs(0); r != want {
		t.Fatalf("got  %s\nwant %s", r, want)
	}
	if out["table_start_index"] != 111.0 || out["cells_filled"] != 4.0 {
		t.Fatalf("%v", out)
	}
	env.CallJSON("create_table_with_data", map[string]any{"document_id": "doc1", "table_data": `[["a"],["b","c"]]`, "index": 500, "bold_headers": false}, &out)
	if r := log.reqs(1); !strings.HasPrefix(r, `[{"insertTable":{"columns":2,"location":{"index":110},"rows":2}}`) || strings.Contains(r, "bold") {
		t.Fatalf("%s", r)
	}
	if out["note"] == nil {
		t.Fatal("moved index should be reported")
	}
	if msg := env.CallErr("create_table_with_data", map[string]any{"document_id": "doc1", "table_data": [][]string{{"a"}}, "index": 80}); !strings.Contains(msg, "inside the table at 76-101") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("create_table_with_data", map[string]any{"document_id": "doc1", "table_data": [][]string{}}); !strings.Contains(msg, "at least one row") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("create_table_with_data", map[string]any{"document_id": "doc1", "table_data": [][]string{{"a"}}, "header_rows": 2}); !strings.Contains(msg, "header_rows must be between") {
		t.Fatal(msg)
	}
}

func TestManageDocTab(t *testing.T) {
	env, log := setup(t, sampleDoc())
	log.reply = func(b map[string]any) any {
		if strings.Contains(js(b), "addDocumentTab") {
			return map[string]any{"replies": []map[string]any{{"addDocumentTab": map[string]any{"tabProperties": map[string]any{"tabId": "t.abc"}}}}}
		}
		return map[string]any{"replies": []map[string]any{}}
	}
	var out map[string]any
	env.CallJSON("manage_doc_tab", map[string]any{"document_id": "doc1", "action": "create", "title": "Sources", "parent_tab_id": "t.0"}, &out)
	if out["tab_id"] != "t.abc" || log.reqs(0) != `[{"addDocumentTab":{"tabProperties":{"parentTabId":"t.0","title":"Sources"}}}]` {
		t.Fatalf("%v %s", out, log.reqs(0))
	}
	env.CallJSON("manage_doc_tab", map[string]any{"document_id": "doc1", "action": "rename", "tab_id": "t.0", "title": "Main"}, nil)
	if log.reqs(1) != `[{"updateDocumentTabProperties":{"fields":"title","tabProperties":{"tabId":"t.0","title":"Main"}}}]` {
		t.Fatal(log.reqs(1))
	}
	env.CallJSON("manage_doc_tab", map[string]any{"document_id": "doc1", "action": "delete", "tab_id": "t.abc"}, nil)
	if log.reqs(2) != `[{"deleteTab":{"tabId":"t.abc"}}]` {
		t.Fatal(log.reqs(2))
	}
	env.CallJSON("manage_doc_tab", map[string]any{"document_id": "doc1", "action": "populate_from_markdown", "tab_id": "t.0", "markdown_text": "Hello"}, nil)
	if r := log.reqs(3); !strings.HasPrefix(r, `[{"deleteContentRange":{"range":{"endIndex":110,"startIndex":1,"tabId":"t.0"}}},{"insertText":{"location":{"index":1,"tabId":"t.0"},"text":"Hello\n"}}`) {
		t.Fatalf("%s", r)
	}
	env.CallJSON("manage_doc_tab", map[string]any{"document_id": "doc1", "action": "populate_from_markdown", "tab_id": "t.0", "markdown_text": "More", "replace_existing": false}, nil)
	if r := log.reqs(4); !strings.HasPrefix(r, `[{"insertText":{"location":{"index":110,"tabId":"t.0"},"text":"\n"}},{"insertText":{"location":{"index":111,"tabId":"t.0"},"text":"More\n"}}`) {
		t.Fatalf("%s", r)
	}
	if msg := env.CallErr("manage_doc_tab", map[string]any{"document_id": "doc1", "action": "delete"}); !strings.Contains(msg, "tab_id is required") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_doc_tab", map[string]any{"document_id": "doc1", "action": "populate_from_markdown", "tab_id": "t.7", "markdown_text": "x"}); !strings.Contains(msg, `tab "t.7" not found`) {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_doc_tab", map[string]any{"document_id": "doc1", "action": "move"}); !strings.Contains(msg, "action must be one of") {
		t.Fatal(msg)
	}
}

func TestDocumentComments(t *testing.T) {
	env := wstest.New(t)
	env.Fake.On("GET", gapi.Drive, "/files/{id}/comments", func(r *gapitest.Req) any {
		if r.Param("id") != "doc1" {
			t.Errorf("%s", r)
		}
		return map[string]any{"comments": []map[string]any{{"id": "c1", "content": "Hi", "author": map[string]any{"displayName": "Ana"}}}}
	})
	env.Fake.On("POST", gapi.Drive, "/files/{id}/comments", func(r *gapitest.Req) any {
		return map[string]any{"id": "c2", "content": r.BodyMap()["content"]}
	})
	env.Register(New(env.Deps))
	var out struct {
		Count int `json:"count"`
	}
	env.CallJSON("list_document_comments", map[string]any{"document_id": "https://docs.google.com/document/d/doc1/edit"}, &out)
	if out.Count != 1 {
		t.Fatalf("%+v", out)
	}
	env.CallJSON("manage_document_comment", map[string]any{"document_id": "doc1", "action": "create", "content": "Looks good"}, nil)
}

func TestGoogleErrorIsShown(t *testing.T) {
	env := wstest.New(t)
	env.Fake.On("GET", gapi.Docs, "/documents/{id}", func(r *gapitest.Req) any {
		return gapitest.Error(403, "PERMISSION_DENIED", "The caller does not have permission")
	})
	env.Register(New(env.Deps))
	if msg := env.CallErr("inspect_doc_structure", map[string]any{"document_id": "doc1"}); !strings.Contains(msg, "Google Docs returned HTTP 403") {
		t.Fatal(msg)
	}
}

func TestReadOnlyAndTiers(t *testing.T) {
	env := wstest.New(t, wstest.ReadOnly)
	env.Register(New(env.Deps))
	got := strings.Join(env.ToolNames(), ",")
	if got != "get_doc_content,search_docs,list_docs_in_folder,get_doc_as_markdown,list_document_comments,inspect_doc_structure,debug_table_structure" {
		t.Fatalf("read-only tools: %s", got)
	}
	env = wstest.New(t, wstest.Tier("core"))
	env.Register(New(env.Deps))
	if got := strings.Join(env.ToolNames(), ","); got != "get_doc_content,create_doc,modify_doc_text" {
		t.Fatalf("core tools: %s", got)
	}
	env = wstest.New(t, wstest.Tier("extended"))
	env.Register(New(env.Deps))
	if n := len(env.ToolNames()); n != 12 {
		t.Fatalf("extended: %v", env.ToolNames())
	}
	if !strings.Contains(env.Reg.Instructions(), "Google Docs") {
		t.Fatal("instructions")
	}
	env = wstest.New(t)
	env.Register(New(env.Deps))
	if n := len(env.ToolNames()); n != 19 {
		t.Fatalf("complete: %v", env.ToolNames())
	}
}

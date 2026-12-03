package slides

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

const deckJSON = `{
 "presentationId":"P1","title":"Cells","revisionId":"r9",
 "pageSize":{"width":{"magnitude":9144000,"unit":"EMU"},"height":{"magnitude":5143500,"unit":"EMU"}},
 "masters":[{"objectId":"m1","masterProperties":{"displayName":"Simple"}}],
 "layouts":[
  {"objectId":"L_title","layoutProperties":{"masterObjectId":"m1","name":"TITLE","displayName":"Title slide"},
   "pageElements":[{"objectId":"lp1","shape":{"placeholder":{"type":"CENTERED_TITLE"}}},{"objectId":"lp2","shape":{"placeholder":{"type":"SUBTITLE"}}}]},
  {"objectId":"L_body","layoutProperties":{"masterObjectId":"m1","name":"TITLE_AND_BODY","displayName":"Title and body"},
   "pageElements":[{"objectId":"lp3","shape":{"placeholder":{"type":"TITLE"}}},{"objectId":"lp4","shape":{"placeholder":{"type":"BODY","index":1}}}]}],
 "slides":[
  {"objectId":"s1","slideProperties":{"layoutObjectId":"L_title","masterObjectId":"m1",
    "notesPage":{"objectId":"n1","notesProperties":{"speakerNotesObjectId":"n1b"},
      "pageElements":[{"objectId":"n1b","shape":{"shapeType":"TEXT_BOX","text":{"textElements":[{"paragraphMarker":{}},{"textRun":{"content":"Say hello\n"}}]}}}]}},
   "pageElements":[
    {"objectId":"t1","size":{"width":{"magnitude":3000000,"unit":"EMU"},"height":{"magnitude":1000000,"unit":"EMU"}},
     "transform":{"scaleX":2,"scaleY":1,"translateX":127000,"translateY":254000,"unit":"EMU"},
     "shape":{"shapeType":"TEXT_BOX","placeholder":{"type":"CENTERED_TITLE"},"text":{"textElements":[
       {"startIndex":0,"endIndex":11,"paragraphMarker":{"style":{"alignment":"CENTER"}}},
       {"startIndex":0,"endIndex":6,"textRun":{"content":"Plant ","style":{"bold":true,"fontSize":{"magnitude":28,"unit":"PT"},
         "foregroundColor":{"opaqueColor":{"rgbColor":{"red":1,"green":0,"blue":0}}}}}},
       {"startIndex":6,"endIndex":12,"textRun":{"content":"Cells\n","style":{}}}]}}},
    {"objectId":"g1","transform":{"scaleX":1,"scaleY":1,"translateX":1270000,"translateY":0,"unit":"EMU"},
     "elementGroup":{"children":[
       {"objectId":"img1","size":{"width":{"magnitude":100,"unit":"PT"},"height":{"magnitude":50,"unit":"PT"}},
        "transform":{"scaleX":1,"scaleY":1,"translateX":12700,"translateY":12700,"unit":"EMU"},
        "image":{"contentUrl":"https://lh3.googleusercontent.com/x","sourceUrl":"https://example.org/cell.png"}}]}}]},
  {"objectId":"s2","slideProperties":{"layoutObjectId":"L_body","masterObjectId":"m1"},
   "pageElements":[
    {"objectId":"tbl","table":{"rows":1,"columns":2,"tableRows":[{"tableCells":[
      {"text":{"textElements":[{"textRun":{"content":"Nucleus\n"}}]}},{"text":{"textElements":[{"textRun":{"content":"DNA\n"}}]}}]}]}}]}]
}`

func newEnv(t *testing.T) *wstest.Env {
	env := wstest.New(t)
	env.Fake.On("GET", gapi.Slides, "/presentations/{id}", func(r *gapitest.Req) any {
		if r.Param("id") != "P1" {
			return gapitest.Error(404, "notFound", "Requested entity was not found.")
		}
		return json.RawMessage(deckJSON)
	})
	env.Register(New(env.Deps))
	return env
}

func TestDeckDigest(t *testing.T) {
	env := newEnv(t)
	var out struct {
		Title  string `json:"title"`
		URL    string `json:"url"`
		Count  int    `json:"slide_count"`
		Slides []struct {
			ID       string `json:"slide_id"`
			Title    string `json:"title"`
			Layout   string `json:"layout"`
			Elements int    `json:"elements"`
			Notes    int    `json:"notes_chars"`
		} `json:"slides"`
		Size    map[string]float64 `json:"page_size_pt"`
		Layouts []struct {
			Layouts []struct {
				Name         string   `json:"name"`
				Placeholders []string `json:"placeholders"`
				UsedBy       int      `json:"used_by_slides"`
			} `json:"layouts"`
		} `json:"layouts"`
	}
	env.CallJSON("get_presentation", map[string]any{"presentation_id": "https://docs.google.com/presentation/d/P1/edit#slide=id.s1"}, &out)
	if out.Title != "Cells" || out.Count != 2 || len(out.Slides) != 2 || out.URL != "https://docs.google.com/presentation/d/P1/edit" {
		t.Fatalf("got %+v", out)
	}
	s1 := out.Slides[0]
	if s1.Title != "Plant Cells" || s1.Layout != "Title slide" || s1.Elements != 3 || s1.Notes != 9 {
		t.Fatalf("slide 1 %+v", s1)
	}
	if out.Size["w"] != 720 || out.Size["h"] != 405 {
		t.Fatalf("size %v", out.Size)
	}
	if len(out.Layouts) != 1 || out.Layouts[0].Layouts[1].Placeholders[1] != "BODY#1" || out.Layouts[0].Layouts[0].UsedBy != 1 {
		t.Fatalf("layouts %+v", out.Layouts)
	}
}

func TestPageAndMarkup(t *testing.T) {
	env := newEnv(t)
	var pg struct {
		Elements []map[string]any `json:"elements"`
		NotesID  string           `json:"speaker_notes_shape_id"`
		Notes    string           `json:"speaker_notes"`
	}
	env.CallJSON("get_presentation", map[string]any{"presentation_id": "P1", "action": "page", "page_id": "s1"}, &pg)
	if pg.NotesID != "n1b" || pg.Notes != "Say hello" || pg.Elements[0]["text"] != "Plant Cells" || pg.Elements[1]["type"] != "group" {
		t.Fatalf("page %+v", pg)
	}
	env.CallJSON("get_presentation", map[string]any{"presentation_id": "P1", "action": "page", "page_id": "s2"}, &pg)
	if cells := pg.Elements[0]["cells"].([]any); cells[0].([]any)[1] != "DNA" {
		t.Fatalf("table %+v", pg.Elements)
	}

	var mk struct {
		Elements []map[string]any `json:"elements"`
		Styles   []map[string]any `json:"styles"`
		Notes    map[string]any   `json:"notes"`
	}
	env.CallJSON("get_presentation", map[string]any{"presentation_id": "P1", "action": "markup", "page_id": "s1"}, &mk)
	title := mk.Elements[0]
	if b := title["box"].(map[string]any); b["x"] != 10.0 || b["y"] != 20.0 || b["w"] != 472.44 || b["h"] != 78.74 {
		t.Fatalf("box %v", b)
	}
	para := title["paragraphs"].([]any)[0].(map[string]any)
	if para["align"] != "CENTER" || len(para["runs"].([]any)) != 2 {
		t.Fatalf("paragraph %v", para)
	}
	if len(mk.Styles) != 1 || mk.Styles[0]["color"] != "#FF0000" || mk.Styles[0]["size"] != 28.0 || mk.Styles[0]["bold"] != true {
		t.Fatalf("styles %v", mk.Styles)
	}
	if mk.Notes["id"] != "n1b" {
		t.Fatalf("notes %v", mk.Notes)
	}

	// A target inside a group comes back with page coordinates and its group.
	env.CallJSON("get_presentation", map[string]any{"presentation_id": "P1", "action": "markup", "page_id": "s1", "targets": []string{"img1"}}, &mk)
	img := mk.Elements[0]
	if img["group"] != "g1" || img["kind"] != "image" || img["box"].(map[string]any)["x"] != 101.0 || img["box"].(map[string]any)["w"] != 100.0 {
		t.Fatalf("grouped target %v", img)
	}
	if msg := env.CallErr("get_presentation", map[string]any{"presentation_id": "P1", "action": "markup", "page_id": "s1", "targets": []string{"zz"}}); !strings.Contains(msg, "not on this page: zz") {
		t.Fatal(msg)
	}
	var raw map[string]any
	env.CallJSON("get_presentation", map[string]any{"presentation_id": "P1", "action": "markup", "page_id": "s1", "targets": "t1,notes", "raw": true}, &raw)
	if els := raw["pageElements"].([]any); len(els) != 1 || raw["notesPage"] == nil {
		t.Fatalf("raw %v", raw)
	}
	if msg := env.CallErr("get_presentation", map[string]any{"presentation_id": "P1", "action": "page"}); !strings.Contains(msg, "page_id is required") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("get_presentation", map[string]any{"presentation_id": "missing"}); !strings.Contains(msg, "HTTP 404") {
		t.Fatal(msg)
	}
}

func TestRotatedBoxAndGroupTargets(t *testing.T) {
	// A 100 x 20 pt rectangle rotated 90 degrees about its origin at (200, 100).
	m := affine{a: 0, b: 1, c: -1, d: 0, e: 200 * emuPerPt, f: 100 * emuPerPt}
	sz := &size{Width: dim{Magnitude: 100, Unit: "PT"}, Height: dim{Magnitude: 20, Unit: "PT"}}
	b := box(m, sz)
	if b["x"] != 180 || b["y"] != 100 || b["w"] != 20 || b["h"] != 100 || b["rotation"] != 90 {
		t.Fatalf("rotated box %v", b)
	}
	env := newEnv(t)
	var mk struct {
		Elements []map[string]any `json:"elements"`
	}
	env.CallJSON("get_presentation", map[string]any{"presentation_id": "P1", "action": "markup", "page_id": "s1", "targets": []string{"g1", "img1"}}, &mk)
	if len(mk.Elements) != 1 || mk.Elements[0]["id"] != "g1" {
		t.Fatalf("group with child target: %+v", mk.Elements)
	}
	var raw map[string]any
	env.CallJSON("get_presentation", map[string]any{"presentation_id": "P1", "action": "markup", "page_id": "s1", "targets": []string{"g1", "img1"}, "raw": true}, &raw)
	if els := raw["pageElements"].([]any); len(els) != 1 {
		t.Fatalf("raw group with child target: %v", raw)
	}
}

func TestLayoutsAfter(t *testing.T) {
	env := newEnv(t)
	var out struct {
		Masters []map[string]any `json:"masters"`
	}
	env.CallJSON("get_presentation", map[string]any{"presentation_id": "P1", "action": "layouts", "after": "s2"}, &out)
	if len(out.Masters) != 1 || out.Masters[0]["name"] != "Simple" {
		t.Fatalf("got %+v", out)
	}
	if msg := env.CallErr("get_presentation", map[string]any{"presentation_id": "P1", "action": "layouts", "after": "nope"}); !strings.Contains(msg, "not a slide ID") {
		t.Fatal(msg)
	}
}

func TestBatchUpdate(t *testing.T) {
	env := newEnv(t)
	env.Fake.On("POST", gapi.Slides, "/presentations/{call}", func(r *gapitest.Req) any {
		if r.Param("call") != "P1:batchUpdate" {
			t.Errorf("path %s", r.Path)
		}
		return map[string]any{"replies": []any{map[string]any{"createShape": map[string]any{"objectId": "box1"}}, map[string]any{},
			map[string]any{"replaceAllText": map[string]any{"occurrencesChanged": 3}}}}
	})
	var out struct {
		Replies []map[string]any `json:"replies"`
	}
	reqs := `[{"createShape":{"objectId":"box1","shapeType":"TEXT_BOX","elementProperties":{"pageObjectId":"s1"}}},
		{"insertText":{"objectId":"box1","text":"Hi"}},{"replaceAllText":{"containsText":{"text":"a"},"replaceText":"b"}}]`
	env.CallJSON("batch_update_presentation", map[string]any{"presentation_id": "P1", "requests": reqs}, &out)
	if len(out.Replies) != 2 || out.Replies[0]["object_id"] != "box1" || out.Replies[1]["occurrences_changed"] != 3.0 {
		t.Fatalf("replies %+v", out.Replies)
	}
	if msg := env.CallErr("batch_update_presentation", map[string]any{"presentation_id": "P1",
		"requests": []any{map[string]any{"insertText": map[string]any{"objectId": "s1", "text": "x"}}}}); !strings.Contains(msg, "is a page, not a shape") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("batch_update_presentation", map[string]any{"presentation_id": "P1",
		"requests": []any{map[string]any{"deleteObject": map[string]any{}, "createSlide": map[string]any{}}}}); !strings.Contains(msg, "exactly one") {
		t.Fatal(msg)
	}
}

func TestRenderAndCreate(t *testing.T) {
	env := newEnv(t)
	env.Fake.On("GET", gapi.Slides, "/presentations/{id}/pages/{page}/thumbnail", func(r *gapitest.Req) any {
		if r.Follow != "contentUrl" || r.Query.Get("thumbnailProperties.thumbnailSize") != "LARGE" {
			t.Errorf("thumbnail request %s follow=%q", r, r.Follow)
		}
		return gapitest.Bytes([]byte("\x89PNG..."), "image/png", "")
	})
	env.Fake.On("POST", gapi.Slides, "/presentations", func(r *gapitest.Req) any {
		return map[string]any{"presentationId": "P2", "title": r.BodyMap()["title"], "slides": []any{map[string]any{"objectId": "p"}}}
	})
	res := env.CallJSON("render_page_to_image", map[string]any{"presentation_id": "P1", "page_object_id": "s1", "size": "large"}, nil)
	if len(res.Content) != 2 || res.Content[1].Type != "image" || res.Content[1].MimeType != "image/png" {
		t.Fatalf("render %+v", res)
	}
	var created map[string]any
	env.CallJSON("create_presentation", map[string]any{"title": "Biology"}, &created)
	if created["presentation_id"] != "P2" || created["first_slide_id"] != "p" {
		t.Fatalf("create %v", created)
	}
}

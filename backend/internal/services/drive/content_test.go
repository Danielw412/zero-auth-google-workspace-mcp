package drive

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

const (
	mDoc     = "application/vnd.google-apps.document"
	mSheet   = "application/vnd.google-apps.spreadsheet"
	mSlides  = "application/vnd.google-apps.presentation"
	mDrawing = "application/vnd.google-apps.drawing"
	mFolder  = "application/vnd.google-apps.folder"
	mShort   = "application/vnd.google-apps.shortcut"
)

func contentFixture(t *testing.T) (*wstest.Env, *Service) {
	env, svc := newEnv(t)
	long := strings.Repeat("abcdefghij", 300) // 3000 characters
	files := map[string]map[string]any{
		"DOC":  {"id": "DOC", "name": "Essay", "mimeType": mDoc, "webViewLink": "https://docs.google.com/document/d/DOC/edit", "version": "7"},
		"OLD":  {"id": "OLD", "name": "Old doc", "mimeType": mDoc},
		"SH":   {"id": "SH", "name": "Grades", "mimeType": mSheet},
		"SL":   {"id": "SL", "name": "Deck", "mimeType": mSlides},
		"DR":   {"id": "DR", "name": "Diagram", "mimeType": mDrawing},
		"TXT":  {"id": "TXT", "name": "notes.txt", "mimeType": "text/plain", "size": "3000"},
		"PNG":  {"id": "PNG", "name": "photo.png", "mimeType": "image/png", "size": "100"},
		"BIG":  {"id": "BIG", "name": "lecture.pdf", "mimeType": "application/pdf", "size": "20971520", "webViewLink": "https://drive.google.com/file/d/BIG/view"},
		"MP3":  {"id": "MP3", "name": "song.mp3", "mimeType": "audio/mpeg", "size": "100"},
		"FORM": {"id": "FORM", "name": "Quiz", "mimeType": "application/vnd.google-apps.form"},
		"DIR":  {"id": "DIR", "name": "Folder", "mimeType": mFolder},
		"SC":   {"id": "SC", "name": "Link", "mimeType": mShort, "shortcutDetails": map[string]any{"targetId": "TXT", "targetMimeType": "text/plain"}},
		"BIN":  {"id": "BIN", "name": "data.bin", "mimeType": "application/octet-stream", "size": "4", "webContentLink": "https://drive.google.com/uc?id=BIN&export=download"},
	}
	serveFiles(env, files, map[string][]byte{"TXT": []byte(long), "PNG": pngBytes(t), "BIN": {0, 1, 2, 3}})
	env.Fake.On("GET", gapi.Drive, "/files/{id}/export", func(r *gapitest.Req) any {
		mime := r.Query.Get("mimeType")
		switch r.Param("id") + " " + mime {
		case "DOC text/markdown":
			return gapitest.Bytes([]byte("\uFEFF# Essay\n\nText ![][image1]\n\n[image1]: <data:image/png;base64,iVBORw0KGgo=>\n"), mime, "")
		case "OLD text/markdown":
			return gapitest.Error(400, "badRequest", "Export format not supported")
		case "OLD text/plain":
			return gapitest.Bytes([]byte("plain old text"), mime, "")
		case "SH text/csv":
			return gapitest.Bytes([]byte("name,grade\nAnn,A\n"), mime, "")
		case "SL text/plain":
			return gapitest.Bytes([]byte("Slide 1\nHello"), mime, "")
		case "DR image/png":
			return gapitest.Bytes(pngBytes(t), mime, "")
		}
		t.Errorf("unexpected export %s", r)
		return gapitest.Error(400, "badRequest", "no")
	})
	return env, svc
}

func TestGetFileContentGoogleTypes(t *testing.T) {
	env, _ := contentFixture(t)
	res := env.CallJSON("get_drive_file_content", map[string]any{"file_id": "https://docs.google.com/document/d/DOC/edit"}, nil)
	meta := decode(t, res.Content[0].Text)
	if meta["format"] != "markdown" || meta["exported_as"] != "text/markdown" || meta["version"] != "7" || meta["resource_uri"] != "gdrive://file/DOC" {
		t.Fatalf("doc meta %v", meta)
	}
	if text := res.Content[1].Text; !strings.HasPrefix(text, "# Essay") || strings.Contains(text, "iVBOR") || !strings.Contains(text, "(embedded image omitted)") {
		t.Fatalf("doc text %q", text)
	}
	res = env.CallJSON("get_drive_file_content", map[string]any{"file_id": "OLD"}, nil)
	if meta := decode(t, res.Content[0].Text); meta["exported_as"] != "text/plain" || res.Content[1].Text != "plain old text" {
		t.Fatalf("fallback %v %q", meta, res.Content[1].Text)
	}
	res = env.CallJSON("get_drive_file_content", map[string]any{"file_id": "SH"}, nil)
	if meta := decode(t, res.Content[0].Text); meta["format"] != "csv" || !strings.Contains(meta["notes"].([]any)[0].(string), "read_sheet_values") ||
		res.Content[1].Text != "name,grade\nAnn,A" {
		t.Fatalf("sheet %v %q", meta, res.Content[1].Text)
	}
	res = env.CallJSON("get_drive_file_content", map[string]any{"file_id": "SL"}, nil)
	if res.Content[1].Text != "Slide 1\nHello" {
		t.Fatalf("slides %q", res.Content[1].Text)
	}
	res = env.CallJSON("get_drive_file_content", map[string]any{"file_id": "DR"}, nil)
	if len(res.Content) != 2 || res.Content[1].Type != "image" || res.Content[1].MimeType != "image/png" {
		t.Fatalf("drawing %+v", res.Content)
	}
	res = env.CallJSON("get_drive_file_content", map[string]any{"file_id": "FORM"}, nil)
	if meta := decode(t, res.Content[0].Text); meta["format"] != "unsupported" || !strings.Contains(meta["notes"].([]any)[0].(string), "get_form") || len(res.Content) != 1 {
		t.Fatalf("form %v", meta)
	}
	if msg := env.CallErr("get_drive_file_content", map[string]any{"file_id": "DIR"}); !strings.Contains(msg, "list_drive_items") {
		t.Fatal(msg)
	}
}

func TestGetFileContentFiles(t *testing.T) {
	env, _ := contentFixture(t)
	res := env.CallJSON("get_drive_file_content", map[string]any{"file_id": "SC", "max_chars": 1000}, nil)
	meta := decode(t, res.Content[0].Text)
	if meta["file_id"] != "TXT" || meta["opened_via_shortcut"] != "SC" || meta["truncated"] != true || meta["next_offset"] != float64(1000) ||
		meta["text_chars"] != float64(3000) || len([]rune(res.Content[1].Text)) != 1000 || meta["size_bytes"] != float64(3000) {
		t.Fatalf("page 1 %v", meta)
	}
	res = env.CallJSON("get_drive_file_content", map[string]any{"file_id": "TXT", "offset": 2500, "max_chars": 1000}, nil)
	if meta := decode(t, res.Content[0].Text); meta["truncated"] != nil || meta["offset"] != float64(2500) || len(res.Content[1].Text) != 500 {
		t.Fatalf("last page %v", meta)
	}
	if msg := env.CallErr("get_drive_file_content", map[string]any{"file_id": "TXT", "offset": 5000}); !strings.Contains(msg, "past the end") {
		t.Fatal(msg)
	}
	res = env.CallJSON("get_drive_file_content", map[string]any{"file_id": "PNG"}, nil)
	if meta := decode(t, res.Content[0].Text); meta["format"] != "image" || len(res.Content) != 2 || res.Content[1].Type != "image" {
		t.Fatalf("image %v %+v", meta, res.Content)
	}
	env.Fake.Reset()
	if msg := env.CallErr("get_drive_file_content", map[string]any{"file_id": "BIG"}); !strings.Contains(msg, "20.0 MB") || !strings.Contains(msg, "ATTACHMENT_MAX_BYTES") ||
		!strings.Contains(msg, "https://drive.google.com/file/d/BIG/view") {
		t.Fatal(msg)
	}
	res = env.CallJSON("get_drive_file_content", map[string]any{"file_id": "MP3"}, nil)
	if meta := decode(t, res.Content[0].Text); !strings.Contains(meta["notes"].([]any)[0].(string), "Audio and video") {
		t.Fatalf("audio %v", meta)
	}
	for _, r := range env.Fake.Requests() {
		if r.Download {
			t.Errorf("downloaded %s although it is too large or audio", r)
		}
	}
	res = env.CallJSON("get_drive_file_content", map[string]any{"file_id": "BIN"}, nil)
	if meta := decode(t, res.Content[0].Text); meta["format"] != "unsupported" {
		t.Fatalf("binary %v", meta)
	}
}

func TestDownloadURL(t *testing.T) {
	env, _ := newEnv(t)
	serveFiles(env, map[string]map[string]any{
		"DOC": {"id": "DOC", "name": "Essay", "mimeType": mDoc, "webViewLink": "https://docs.google.com/document/d/DOC/edit", "exportLinks": map[string]any{
			"application/pdf": "https://docs.google.com/export?pdf", mimeDocx: "https://docs.google.com/export?docx", "text/markdown": "https://docs.google.com/export?md",
		}},
		"BIN": {"id": "BIN", "name": "data.zip", "mimeType": "application/zip", "size": "1234", "webContentLink": "https://drive.google.com/uc?id=BIN&export=download",
			"capabilities": map[string]any{"canDownload": false}},
	}, nil)
	out := callMap(env, "get_drive_file_download_url", map[string]any{"file_id": "DOC"})
	if out["download_url"] != "https://docs.google.com/export?pdf" || out["download_format"] != "pdf" || len(out["export_formats"].([]any)) != 3 {
		t.Fatalf("doc default %v", out)
	}
	out = callMap(env, "get_drive_file_download_url", map[string]any{"file_id": "DOC", "export_format": ".DOCX"})
	if out["download_url"] != "https://docs.google.com/export?docx" || out["download_mime_type"] != mimeDocx {
		t.Fatalf("docx %v", out)
	}
	out = callMap(env, "get_drive_file_download_url", map[string]any{"file_id": "DOC", "export_format": "markdown"})
	if out["download_format"] != "md" {
		t.Fatalf("md %v", out)
	}
	if msg := env.CallErr("get_drive_file_download_url", map[string]any{"file_id": "DOC", "export_format": "xlsx"}); !strings.Contains(msg, "docx, md, pdf") {
		t.Fatal(msg)
	}
	out = callMap(env, "get_drive_file_download_url", map[string]any{"file_id": "BIN", "export_format": "pdf"})
	notes := strings.Join(toStrings(out["notes"]), " | ")
	if out["download_url"] != "https://drive.google.com/uc?id=BIN&export=download" || out["size_bytes"] != float64(1234) ||
		!strings.Contains(notes, "only applies to Google") || !strings.Contains(notes, "disabled") || !strings.Contains(notes, "resource_uri") {
		t.Fatalf("binary %v", out)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestResourceProvider(t *testing.T) {
	env, svc := contentFixture(t)
	p := &resourceProvider{svc: svc}
	if p.Template().URITemplate != "gdrive://file/{file_id}" {
		t.Fatal(p.Template())
	}
	if l, err := p.List(context.Background()); err != nil || len(l) != 0 {
		t.Fatal(l, err)
	}
	res, err := p.Read(context.Background(), "gdrive://file/TXT")
	if err != nil || res.Contents[0].MimeType != "text/plain" || len(res.Contents[0].Text) != 3000 {
		t.Fatalf("text resource %+v %v", res, err)
	}
	res, err = p.Read(context.Background(), "gdrive://file/DOC")
	if err != nil || res.Contents[0].MimeType != "text/markdown" || !strings.HasPrefix(res.Contents[0].Text, "# Essay") {
		t.Fatalf("doc resource %+v %v", res, err)
	}
	res, err = p.Read(context.Background(), "gdrive://file/PNG")
	if err != nil || res.Contents[0].Blob == "" || res.Contents[0].Text != "" {
		t.Fatalf("png resource %+v %v", res, err)
	}
	if b, _ := base64.StdEncoding.DecodeString(res.Contents[0].Blob); string(b) != string(pngBytes(t)) {
		t.Fatal("blob differs")
	}
	for _, uri := range []string{"gdrive://file/", "gdrive://file/a%2Fb", "gdrive://file/missing"} {
		if _, err := p.Read(context.Background(), uri); !errors.Is(err, mcp.ErrResourceNotFound) {
			t.Errorf("%s: %v", uri, err)
		}
	}
	if _, err := p.Read(context.Background(), "gdrive://file/BIG"); err == nil || !strings.Contains(err.Error(), "ATTACHMENT_MAX_BYTES") {
		t.Errorf("big: %v", err)
	}
	_ = env
}

func TestResourceEmptyFile(t *testing.T) {
	env, svc := newEnv(t)
	serveFiles(env, map[string]map[string]any{
		"EMPTY":    {"id": "EMPTY", "name": "blank.txt", "mimeType": "text/plain", "size": "0"},
		"EMPTYBIN": {"id": "EMPTYBIN", "name": "blank.bin", "mimeType": "application/octet-stream", "size": "0"},
	}, map[string][]byte{"EMPTY": {}, "EMPTYBIN": {}})
	p := &resourceProvider{svc: svc}
	for _, id := range []string{"EMPTY", "EMPTYBIN"} {
		res, err := p.Read(context.Background(), "gdrive://file/"+id)
		if err != nil {
			t.Fatal(err)
		}
		item := res.Contents[0]
		if item.URI != "gdrive://file/"+id || item.MimeType != "text/plain" || !strings.Contains(item.Text, "empty file") || item.Blob != "" {
			t.Fatalf("%s: %+v", id, item)
		}
		// Valid MCP resource contents: a text (or blob) field is always present.
		b, _ := json.Marshal(item)
		if m := decode(t, string(b)); m["text"] == nil && m["blob"] == nil {
			t.Fatalf("%s: neither text nor blob in %s", id, b)
		}
	}
}

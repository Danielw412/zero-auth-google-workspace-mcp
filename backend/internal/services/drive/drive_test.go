package drive

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

func newEnv(t *testing.T, opts ...wstest.Option) (*wstest.Env, *Service) {
	t.Helper()
	env := wstest.New(t, opts...)
	svc := New(env.Deps)
	env.Register(svc)
	return env, svc
}

// serveFiles answers files.get from metadata and alt=media from contents.
func serveFiles(env *wstest.Env, files map[string]map[string]any, contents map[string][]byte) {
	env.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		id := r.Param("id")
		if r.Query.Get("alt") == "media" {
			b, ok := contents[id]
			if !ok {
				env.T.Errorf("unexpected download of %s", id)
				return gapitest.Error(404, "notFound", "no content")
			}
			mime, _ := files[id]["mimeType"].(string)
			return gapitest.Bytes(b, mime, "")
		}
		if r.Query.Get("supportsAllDrives") != "true" || !strings.Contains(r.Query.Get("fields"), "shortcutDetails") {
			env.T.Errorf("files.get query %v", r.Query)
		}
		if m, ok := files[id]; ok {
			return m
		}
		return gapitest.Error(404, "notFound", "File not found: "+id+".")
	})
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return m
}

func callMap(env *wstest.Env, tool string, args map[string]any) map[string]any {
	env.T.Helper()
	var out map[string]any
	env.CallJSON(tool, args, &out)
	return out
}

func pngBytes(t *testing.T) []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTiersReadOnlyAndInstructions(t *testing.T) {
	core := "search_drive_files,get_drive_file_content,get_drive_file_download_url,create_drive_file,create_drive_folder," +
		"import_to_google_doc,import_to_google_sheets,import_to_google_slides,get_drive_shareable_link"
	extended := core + ",list_drive_items,copy_drive_file,update_drive_file,manage_drive_access,set_drive_file_permissions"
	complete := extended + ",get_drive_file_permissions,check_drive_file_public_access,delete_drive_file"
	for tier, want := range map[string]string{"core": core, "extended": extended, "complete": complete} {
		env, _ := newEnv(t, wstest.Tier(tier))
		if got := strings.Join(env.ToolNames(), ","); got != want {
			t.Errorf("tier %s:\n got %s\nwant %s", tier, got, want)
		}
	}
	env, _ := newEnv(t, wstest.ReadOnly)
	want := "search_drive_files,get_drive_file_content,get_drive_file_download_url,get_drive_shareable_link,list_drive_items," +
		"get_drive_file_permissions,check_drive_file_public_access"
	if got := strings.Join(env.ToolNames(), ","); got != want {
		t.Errorf("read-only tools: %s", got)
	}
	if !strings.Contains(env.Reg.Instructions(), "Google Drive (live through Apps Script)") {
		t.Error("instructions not registered")
	}
	for _, tool := range env.Reg.Tools() {
		if !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s is not read-only", tool.Name)
		}
	}
}

func TestGoogleErrorIsShown(t *testing.T) {
	env, _ := newEnv(t)
	serveFiles(env, nil, nil)
	msg := env.CallErr("get_drive_shareable_link", map[string]any{"file_id": "https://docs.google.com/document/d/missing1/edit"})
	if !strings.Contains(msg, "Google Drive returned HTTP 404") || !strings.Contains(msg, "missing1") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("get_drive_shareable_link", map[string]any{"file_id": "a b"}); !strings.Contains(msg, "not a valid Google ID") {
		t.Fatal(msg)
	}
}

func TestSearchPlainWords(t *testing.T) {
	env, _ := newEnv(t)
	env.Fake.On("GET", gapi.Drive, "/files", func(r *gapitest.Req) any {
		q := r.Query
		want := "((name contains 'bio\\'s notes' or fullText contains 'bio\\'s notes') and trashed = false) and mimeType = 'application/pdf'"
		if q.Get("q") != want || q.Get("corpora") != "allDrives" || q.Get("includeItemsFromAllDrives") != "true" ||
			q.Get("supportsAllDrives") != "true" || q.Get("pageSize") != "10" || !strings.Contains(q.Get("fields"), "permissions(type,role)") ||
			!strings.Contains(q.Get("fields"), "lastModifyingUser") {
			t.Errorf("list query %v", q)
		}
		return map[string]any{"files": []map[string]any{{
			"id": "f1", "name": "Bio notes.pdf", "mimeType": "application/pdf", "size": "2048", "webViewLink": "https://drive.google.com/file/d/f1/view",
			"modifiedTime": "2026-10-01T10:00:00Z", "createdTime": "2026-09-01T10:00:00Z",
			"lastModifyingUser": map[string]any{"displayName": "Ann", "emailAddress": "ann@example.com"},
			"permissions":       []map[string]any{{"type": "user", "role": "owner"}, {"type": "anyone", "role": "reader"}},
		}}, "nextPageToken": "tok2", "incompleteSearch": true}
	})
	out := callMap(env, "search_drive_files", map[string]any{"query": "bio's notes", "file_type": "pdfs"})
	files := out["files"].([]any)
	f := files[0].(map[string]any)
	if len(files) != 1 || f["id"] != "f1" || f["size_bytes"] != float64(2048) || f["anyone_with_link"] != "reader" ||
		f["last_modified_by"] != "Ann <ann@example.com>" || f["url"] == nil || f["created_time"] == nil {
		t.Fatalf("file %v", f)
	}
	if out["next_page_token"] != "tok2" || out["incomplete_search"] != true || out["warning"] == nil {
		t.Fatalf("out %v", out)
	}
}

func TestSearchStructuredQuery(t *testing.T) {
	env, _ := newEnv(t)
	var got []string
	env.Fake.On("GET", gapi.Drive, "/files", func(r *gapitest.Req) any {
		got = append(got, r.Query.Get("q"))
		if r.Query.Get("driveId") != "" && (r.Query.Get("corpora") != "drive" || r.Query.Get("orderBy") != "modifiedTime desc,name") {
			t.Errorf("shared drive query %v", r.Query)
		}
		if r.Query.Get("fields") == "nextPageToken,incompleteSearch,files("+listFieldsShort+")" {
			return map[string]any{"files": []map[string]any{{"id": "x", "name": "X", "mimeType": "text/plain", "size": "3"}}}
		}
		return map[string]any{"files": []any{}}
	})
	callMap(env, "search_drive_files", map[string]any{"query": "title contains 'title' and modifiedDate > '2026-01-01'"})
	callMap(env, "search_drive_files", map[string]any{"query": "name contains 'trashed = true' "})
	callMap(env, "search_drive_files", map[string]any{"query": "trashed=true and starred = true"})
	out := callMap(env, "search_drive_files", map[string]any{"query": "'F1' in parents", "drive_id": "D1", "order_by": "modifiedTime DESC, name", "include_trashed": true})
	if out["note"] == nil {
		t.Errorf("empty result without note: %v", out)
	}
	out = callMap(env, "search_drive_files", map[string]any{"query": "report", "detailed": false, "file_type": "image/*", "corpora": "user"})
	f := out["files"].([]any)[0].(map[string]any)
	if len(f) != 3 || f["size_bytes"] != nil {
		t.Errorf("short entry %v", f)
	}
	want := []string{
		"(name contains 'title' and modifiedTime > '2026-01-01') and trashed = false",
		"(name contains 'trashed = true') and trashed = false",
		"trashed=true and starred = true",
		"'F1' in parents",
		"((name contains 'report' or fullText contains 'report') and trashed = false) and mimeType contains 'image/'",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("queries:\n%s", strings.Join(got, "\n"))
	}
	for args, msg := range map[string]string{
		`{"query":" "}`:                         "query is required",
		`{"query":"x","order_by":"size desc"}`:  "order_by",
		`{"query":"x","file_type":"spaceship"}`: "unknown file_type",
		`{"query":"x","corpora":"drive"}`:       "needs drive_id",
		`{"query":"x","file_type":"a/b c"}`:     "not a valid MIME type",
	} {
		var a map[string]any
		_ = json.Unmarshal([]byte(args), &a)
		if got := env.CallErr("search_drive_files", a); !strings.Contains(got, msg) {
			t.Errorf("%s: %s", args, got)
		}
	}
}

func TestListDriveItems(t *testing.T) {
	env, _ := newEnv(t)
	files := map[string]map[string]any{
		"F1":   {"id": "F1", "name": "Homework", "mimeType": "application/vnd.google-apps.folder", "webViewLink": "https://drive.google.com/drive/folders/F1"},
		"SC":   {"id": "SC", "name": "Link to Homework", "mimeType": "application/vnd.google-apps.shortcut", "shortcutDetails": map[string]any{"targetId": "F1", "targetMimeType": "application/vnd.google-apps.folder"}},
		"DOC1": {"id": "DOC1", "name": "Essay", "mimeType": "application/vnd.google-apps.document"},
	}
	serveFiles(env, files, nil)
	var queries []string
	env.Fake.On("GET", gapi.Drive, "/files", func(r *gapitest.Req) any {
		queries = append(queries, r.Query.Get("q"))
		if r.Query.Get("orderBy") != "folder,modifiedTime desc" || r.Query.Get("pageSize") != "100" {
			t.Errorf("list %v", r.Query)
		}
		return map[string]any{"files": []map[string]any{{"id": "DOC1", "name": "Essay", "mimeType": "application/vnd.google-apps.document"}}}
	})
	out := callMap(env, "list_drive_items", nil)
	if out["folder"].(map[string]any)["id"] != "root" || out["count"] != float64(1) {
		t.Fatalf("root %v", out)
	}
	env.Fake.Reset()
	out = callMap(env, "list_drive_items", map[string]any{"folder_id": "https://drive.google.com/drive/folders/F1?usp=sharing", "file_type": "doc"})
	if calls := env.Fake.Calls(); len(calls) != 1 {
		t.Errorf("folder listing took %d round trips", len(calls))
	}
	if out["folder"].(map[string]any)["name"] != "Homework" {
		t.Fatalf("folder %v", out)
	}
	out = callMap(env, "list_drive_items", map[string]any{"folder_id": "SC"})
	if out["folder"].(map[string]any)["id"] != "F1" || out["folder"].(map[string]any)["opened_via_shortcut"] != "SC" {
		t.Fatalf("shortcut folder %v", out)
	}
	want := []string{"'root' in parents and trashed = false",
		"('F1' in parents and trashed = false) and mimeType = 'application/vnd.google-apps.document'",
		"'SC' in parents and trashed = false", "'F1' in parents and trashed = false"}
	if strings.Join(queries, "\n") != strings.Join(want, "\n") {
		t.Fatalf("queries:\n%s", strings.Join(queries, "\n"))
	}
	if msg := env.CallErr("list_drive_items", map[string]any{"folder_id": "DOC1"}); !strings.Contains(msg, "not a folder") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("list_drive_items", map[string]any{"query": "x"}); !strings.Contains(msg, "shared_drives") {
		t.Fatal(msg)
	}
}

func TestListSharedDrives(t *testing.T) {
	env, _ := newEnv(t)
	env.Fake.On("GET", gapi.Drive, "/drives", func(r *gapitest.Req) any {
		if r.Query.Get("q") != "name contains 'Sci'" || r.Query.Get("pageSize") != "100" {
			t.Errorf("drives %v", r.Query)
		}
		return map[string]any{"drives": []map[string]any{
			{"id": "D1", "name": "Science", "capabilities": map[string]any{"canEdit": true, "canShare": false}, "restrictions": map[string]any{"domainUsersOnly": true}},
			{"id": "D2", "name": "Math", "hidden": true},
		}, "nextPageToken": "n"}
	})
	env.Fake.On("GET", gapi.Drive, "/files/{id}/permissions", func(r *gapitest.Req) any {
		if r.Param("id") == "D2" {
			return gapitest.Error(403, "insufficientFilePermissions", "no access")
		}
		return map[string]any{"permissions": []map[string]any{
			{"type": "user", "role": "organizer", "emailAddress": "t@school.org", "displayName": "Teacher"},
			{"type": "user", "role": "writer", "emailAddress": "s@school.org"},
		}}
	})
	out := callMap(env, "list_drive_items", map[string]any{"resource_type": "shared_drives", "query": "name contains 'Sci'", "include_organizers": true})
	drives := out["shared_drives"].([]any)
	d1, d2 := drives[0].(map[string]any), drives[1].(map[string]any)
	if d1["drive_id"] != "D1" || d1["capabilities"].([]any)[0] != "canEdit" || d1["restrictions"].([]any)[0] != "domainUsersOnly" ||
		d1["organizers"].([]any)[0] != "Teacher <t@school.org>" || len(d1["organizers"].([]any)) != 1 {
		t.Fatalf("d1 %v", d1)
	}
	if d2["hidden"] != true || !strings.Contains(d2["organizers_error"].(string), "403") || out["next_page_token"] != "n" {
		t.Fatalf("d2 %v / %v", d2, out)
	}
	if n := len(env.Fake.Calls()); n != 2 {
		t.Errorf("%d round trips, want 2 (drives + one batch)", n)
	}
}

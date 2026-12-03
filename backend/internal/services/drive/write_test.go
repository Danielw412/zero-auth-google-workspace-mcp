package drive

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/bridge"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

var writeFiles = map[string]map[string]any{
	"F1":  {"id": "F1", "name": "School", "mimeType": mFolder},
	"F2":  {"id": "F2", "name": "Archive", "mimeType": mFolder},
	"FSC": {"id": "FSC", "name": "School link", "mimeType": mShort, "shortcutDetails": map[string]any{"targetId": "F1", "targetMimeType": mFolder}},
	"D1":  {"id": "D1", "name": "Essay", "mimeType": mDoc, "parents": []string{"F1"}},
	"S1":  {"id": "S1", "name": "Grades", "mimeType": mSheet},
	"T1":  {"id": "T1", "name": "log.txt", "mimeType": "text/plain", "size": "5", "starred": false},
	"DSC": {"id": "DSC", "name": "Essay link", "mimeType": mShort, "shortcutDetails": map[string]any{"targetId": "D1", "targetMimeType": mDoc}},
}

// recordUploads answers Drive uploads (create and update) and records them.
func recordUploads(env *wstest.Env) *[]*gapitest.Req {
	var reqs []*gapitest.Req
	answer := func(r *gapitest.Req) any {
		reqs = append(reqs, r)
		meta := r.BodyMap()
		id := r.Param("id")
		if id == "" {
			id = "NEW"
		}
		mime, _ := meta["mimeType"].(string)
		if mime == "" && r.Media != nil {
			mime = r.Media.MimeType
		}
		name, _ := meta["name"].(string)
		return map[string]any{"id": id, "name": name, "mimeType": mime, "webViewLink": "https://drive.google.com/file/d/" + id + "/view", "parents": meta["parents"]}
	}
	env.Fake.On("POST", gapi.DriveUpload, "/files", answer)
	env.Fake.On("PATCH", gapi.DriveUpload, "/files/{id}", answer)
	return &reqs
}

func TestCreateDriveFile(t *testing.T) {
	env, _ := newEnv(t)
	serveFiles(env, writeFiles, nil)
	uploads := recordUploads(env)
	var posts []*gapitest.Req
	env.Fake.On("POST", gapi.Drive, "/files", func(r *gapitest.Req) any {
		posts = append(posts, r)
		b := r.BodyMap()
		return map[string]any{"id": "NEWMETA", "name": b["name"], "mimeType": b["mimeType"], "shortcutDetails": b["shortcutDetails"]}
	})

	out := callMap(env, "create_drive_file", map[string]any{"file_name": "notes.md", "content": "# Hi", "folder_id": "https://drive.google.com/drive/folders/FSC"})
	r := (*uploads)[0]
	b := r.BodyMap()
	if r.Method != "POST" || b["name"] != "notes.md" || b["mimeType"] != "text/markdown" || b["parents"].([]any)[0] != "F1" ||
		string(r.MediaBytes()) != "# Hi" || r.Media.MimeType != "text/markdown" || r.Query.Get("supportsAllDrives") != "true" {
		t.Fatalf("upload %s %s %+v", r, r.Body, r.Media)
	}
	if out["created"] != true || out["file"].(map[string]any)["id"] != "NEW" {
		t.Fatalf("out %v", out)
	}

	data := []byte("%PDF-1.4 fake")
	sum := sha256.Sum256(data)
	callMap(env, "create_drive_file", map[string]any{"file_name": "a", "base64_content": base64.StdEncoding.EncodeToString(data),
		"base64_sha256": hex.EncodeToString(sum[:]), "content_mime_type": "application/pdf"})
	r = (*uploads)[1]
	if string(r.MediaBytes()) != string(data) || r.Media.MimeType != "application/pdf" || r.BodyMap()["mimeType"] != "application/pdf" || r.BodyMap()["parents"].([]any)[0] != "root" {
		t.Fatalf("base64 upload %s %+v", r.Body, r.Media)
	}
	callMap(env, "create_drive_file", map[string]any{"file_name": "download", "fileUrl": "https://example.com/x"})
	r = (*uploads)[2]
	if r.Media.URL != "https://example.com/x" || r.Media.MimeType != "" || r.BodyMap()["mimeType"] != nil {
		t.Fatalf("url upload %s %+v", r.Body, r.Media)
	}

	out = callMap(env, "create_drive_file", map[string]any{"file_name": "Essay shortcut", "shortcut_target_id": "https://docs.google.com/document/d/D1/edit", "folder_id": "F2"})
	if p := posts[0].BodyMap(); p["mimeType"] != mShort || p["shortcutDetails"].(map[string]any)["targetId"] != "D1" || p["parents"].([]any)[0] != "F2" {
		t.Fatalf("shortcut %s", posts[0].Body)
	}
	callMap(env, "create_drive_file", map[string]any{"file_name": "Blank", "mime_type": mDoc})
	if p := posts[1].BodyMap(); p["mimeType"] != mDoc || posts[1].Media != nil {
		t.Fatalf("empty doc %s", posts[1].Body)
	}
	callMap(env, "create_drive_file", map[string]any{"file_name": "Sub", "mime_type": mFolder, "folder_id": "F1"})
	if p := posts[2].BodyMap(); p["mimeType"] != mFolder || p["parents"].([]any)[0] != "F1" {
		t.Fatalf("folder %s", posts[2].Body)
	}

	for _, c := range []struct {
		args map[string]any
		msg  string
	}{
		{map[string]any{"file_name": "x"}, "content (text), base64_content or file_url"},
		{map[string]any{"file_name": "x", "content": "a", "file_url": "https://e.com/a"}, "only one of"},
		{map[string]any{"file_name": "x", "file_url": "http://e.com/a"}, "https://"},
		{map[string]any{"file_name": "x", "base64_content": "@@@"}, "not valid base64"},
		{map[string]any{"file_name": "x", "base64_content": "AAAA", "base64_sha256": "00"}, "does not match"},
		{map[string]any{"file_name": "x", "content": "a", "mime_type": mDoc}, "import_to_google_doc"},
		{map[string]any{"file_name": "x", "content": "a", "shortcut_target_id": "D1"}, "no content"},
		{map[string]any{"file_name": "x", "content": "a", "folder_id": "D1"}, "not a folder"},
		{map[string]any{"content": "a"}, "file_name is required"},
	} {
		if msg := env.CallErr("create_drive_file", c.args); !strings.Contains(msg, c.msg) {
			t.Errorf("%v: %s", c.args, msg)
		}
	}
}

func TestCreateFolderAndImports(t *testing.T) {
	env, _ := newEnv(t)
	serveFiles(env, writeFiles, nil)
	uploads := recordUploads(env)
	env.Fake.On("POST", gapi.Drive, "/files", func(r *gapitest.Req) any {
		b := r.BodyMap()
		if b["mimeType"] != mFolder || b["name"] != "Unit 3" || b["parents"].([]any)[0] != "root" {
			t.Errorf("folder %s", r.Body)
		}
		return map[string]any{"id": "NF", "name": "Unit 3", "mimeType": mFolder}
	})
	if out := callMap(env, "create_drive_folder", map[string]any{"folder_name": "Unit 3"}); out["file"].(map[string]any)["id"] != "NF" {
		t.Fatal(out)
	}

	out := callMap(env, "import_to_google_doc", map[string]any{"file_name": "Notes.md", "content": "# Title\n\n**bold**", "folder_id": "F1"})
	r := (*uploads)[0]
	if b := r.BodyMap(); b["name"] != "Notes" || b["mimeType"] != mDoc || r.Media.MimeType != "text/markdown" || b["parents"].([]any)[0] != "F1" {
		t.Fatalf("doc import %s %+v", r.Body, r.Media)
	}
	if out["document_id"] != "NEW" || out["source_format"] != "text/markdown" || out["warning"] != nil {
		t.Fatalf("doc out %v", out)
	}
	callMap(env, "import_to_google_doc", map[string]any{"file_name": "Report", "file_url": "https://example.com/files/report.docx"})
	if r := (*uploads)[1]; r.Media.URL == "" || r.Media.MimeType != mimeDocx || r.BodyMap()["name"] != "Report" {
		t.Fatalf("docx url %s %+v", r.Body, r.Media)
	}
	callMap(env, "import_to_google_sheets", map[string]any{"file_name": "Data", "content": "a,b\n1,2"})
	if r := (*uploads)[2]; r.Media.MimeType != "text/csv" || r.BodyMap()["mimeType"] != mSheet {
		t.Fatalf("csv %s %+v", r.Body, r.Media)
	}
	callMap(env, "import_to_google_sheets", map[string]any{"file_name": "Tabbed", "content": "a\tb\n1\t2"})
	if r := (*uploads)[3]; r.Media.MimeType != "text/tab-separated-values" {
		t.Fatalf("tsv %+v", r.Media)
	}
	out = callMap(env, "import_to_google_slides", map[string]any{"file_name": "Deck", "base64_content": "UEsDBA==", "source_format": "pptx"})
	if r := (*uploads)[4]; r.Media.MimeType != mimePptx || r.BodyMap()["mimeType"] != mSlides || out["presentation_id"] != "NEW" {
		t.Fatalf("pptx %s %+v %v", r.Body, r.Media, out)
	}
	for tool, c := range map[string]struct {
		args map[string]any
		msg  string
	}{
		"import_to_google_slides": {map[string]any{"file_name": "D", "content": "x"}, "does not take content"},
		"import_to_google_doc":    {map[string]any{"file_name": "D.docx", "content": "x"}, "only works for text formats"},
		"import_to_google_sheets": {map[string]any{"file_name": "D", "content": "x", "source_format": "pdf"}, "supported: csv, tsv, xlsx, xls, ods"},
	} {
		if msg := env.CallErr(tool, c.args); !strings.Contains(msg, c.msg) {
			t.Errorf("%s: %s", tool, msg)
		}
	}
	if msg := env.CallErr("import_to_google_slides", map[string]any{"file_name": "Deck", "base64_content": "UEsDBA=="}); !strings.Contains(msg, "set source_format") {
		t.Error(msg)
	}
}

func TestImportConversionWarning(t *testing.T) {
	env, _ := newEnv(t)
	env.Fake.On("POST", gapi.DriveUpload, "/files", func(r *gapitest.Req) any {
		return map[string]any{"id": "X", "name": "Deck", "mimeType": mimePptx}
	})
	out := callMap(env, "import_to_google_slides", map[string]any{"file_name": "Deck.pptx", "base64_content": "UEsDBA=="})
	if !strings.Contains(out["warning"].(string), "instead of converting") {
		t.Fatal(out)
	}
}

func TestCopyDriveFile(t *testing.T) {
	env, _ := newEnv(t)
	serveFiles(env, writeFiles, nil)
	var bodies []map[string]any
	env.Fake.On("POST", gapi.Drive, "/files/{id}/copy", func(r *gapitest.Req) any {
		if r.Param("id") != "D1" {
			t.Errorf("copied %s", r.Param("id"))
		}
		bodies = append(bodies, r.BodyMap())
		return map[string]any{"id": "C1", "name": "Copy", "mimeType": mDoc}
	})
	out := callMap(env, "copy_drive_file", map[string]any{"file_id": "DSC", "new_name": "Essay v2", "parent_folder_id": "FSC"})
	if bodies[0]["name"] != "Essay v2" || bodies[0]["parents"].([]any)[0] != "F1" || out["original_file_id"] != "D1" || out["copied"] != true {
		t.Fatalf("copy %v %v", bodies[0], out)
	}
	callMap(env, "copy_drive_file", map[string]any{"file_id": "D1"})
	if len(bodies[1]) != 0 {
		t.Fatalf("default copy body %v", bodies[1])
	}
	if msg := env.CallErr("copy_drive_file", map[string]any{"file_id": "F1"}); !strings.Contains(msg, "cannot copy folders") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("copy_drive_file", map[string]any{"file_id": "D1", "parent_folder_id": "T1"}); !strings.Contains(msg, "not a folder") {
		t.Fatal(msg)
	}
}

func TestUpdateDriveFileMetadata(t *testing.T) {
	env, _ := newEnv(t)
	serveFiles(env, writeFiles, nil)
	var patch *gapitest.Req
	env.Fake.On("PATCH", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		patch = r
		return map[string]any{"id": r.Param("id"), "name": "Renamed", "mimeType": "text/plain", "starred": true, "writersCanShare": false,
			"properties": map[string]any{"a": "1"}}
	})
	out := callMap(env, "update_drive_file", map[string]any{"file_id": "T1", "name": "Renamed", "starred": true, "add_parents": []string{"FSC"},
		"remove_parents": "root", "writers_can_share": false, "properties": `{"a":"1","b":null}`})
	b := patch.BodyMap()
	if patch.Query.Get("addParents") != "F1" || patch.Query.Get("removeParents") != "root" || b["name"] != "Renamed" || b["starred"] != true ||
		b["writersCanShare"] != false || b["properties"].(map[string]any)["b"] != nil || b["properties"].(map[string]any)["a"] != "1" {
		t.Fatalf("patch %s %s", patch, patch.Body)
	}
	changes := strings.Join(toStrings(out["changes"]), "; ")
	for _, want := range []string{`renamed from "log.txt" to "Renamed"`, "starred", "added to folder F1", "removed from folder root", "set properties a", "removed properties b", "only the owner can share"} {
		if !strings.Contains(changes, want) {
			t.Errorf("changes %q lack %q", changes, want)
		}
	}
	if f := out["file"].(map[string]any); f["writers_can_share"] != false || f["properties"] == nil {
		t.Fatalf("file %v", f)
	}
	// add_parents alone moves the file out of its current folder.
	callMap(env, "update_drive_file", map[string]any{"file_id": "D1", "add_parents": "F2"})
	if patch.Query.Get("addParents") != "F2" || patch.Query.Get("removeParents") != "F1" {
		t.Fatalf("move %s", patch)
	}
	callMap(env, "update_drive_file", map[string]any{"file_id": "D1", "add_parents": "F1"})
	if patch.Query.Get("addParents") != "F1" || patch.Query.Has("removeParents") {
		t.Fatalf("same folder %s", patch)
	}
	// A shortcut's own metadata is changed on the shortcut itself.
	callMap(env, "update_drive_file", map[string]any{"file_id": "DSC", "trashed": true})
	if patch.Param("id") != "DSC" || patch.BodyMap()["trashed"] != true {
		t.Fatalf("shortcut patch %s %s", patch, patch.Body)
	}
	for _, c := range []struct {
		args map[string]any
		msg  string
	}{
		{map[string]any{"file_id": "T1"}, "nothing to update"},
		{map[string]any{"file_id": "T1", "properties": map[string]any{"n": 1}}, "must be a string"},
		{map[string]any{"file_id": "T1", "add_parents": "D1"}, "not a folder"},
		{map[string]any{"file_id": "DSC", "name": "x", "content": "y"}, "separately"},
		{map[string]any{"file_id": "DSC", "writers_can_share": true}, "cannot be set on a shortcut"},
		{map[string]any{"file_id": "D1", "mime_type": "text/plain"}, "cannot be changed"},
		{map[string]any{"file_id": "T1", "mode": "append"}, "needs content"},
		{map[string]any{"file_id": "T1", "source_format": "md", "name": "x"}, "only applies together with new content"},
	} {
		if msg := env.CallErr("update_drive_file", c.args); !strings.Contains(msg, c.msg) {
			t.Errorf("%v: %s", c.args, msg)
		}
	}
}

func TestUpdateDriveFileContent(t *testing.T) {
	env, _ := newEnv(t)
	serveFiles(env, writeFiles, map[string][]byte{"T1": []byte("line1")})
	uploads := recordUploads(env)
	callMap(env, "update_drive_file", map[string]any{"file_id": "DSC", "content": "# New\n\nbody"})
	r := (*uploads)[0]
	if r.Method != "PATCH" || r.Param("id") != "D1" || r.Body != nil || r.Media.MimeType != "text/markdown" || string(r.MediaBytes()) != "# New\n\nbody" {
		t.Fatalf("doc replace %s %s %+v", r, r.Body, r.Media)
	}
	callMap(env, "update_drive_file", map[string]any{"file_id": "S1", "content": "a,b", "name": "Grades 2"})
	if r := (*uploads)[1]; r.Media.MimeType != "text/csv" || r.BodyMap()["name"] != "Grades 2" {
		t.Fatalf("sheet replace %s %+v", r.Body, r.Media)
	}
	out := callMap(env, "update_drive_file", map[string]any{"file_id": "T1", "content": "line2", "mode": "append"})
	if r := (*uploads)[2]; string(r.MediaBytes()) != "line1\nline2" || r.Media.MimeType != "text/plain" {
		t.Fatalf("append %q %+v", r.MediaBytes(), r.Media)
	}
	if !strings.Contains(strings.Join(toStrings(out["changes"]), ";"), "appended 6 characters") {
		t.Fatalf("changes %v", out["changes"])
	}
	callMap(env, "update_drive_file", map[string]any{"file_id": "T1", "content": "top", "mode": "prepend"})
	if r := (*uploads)[3]; string(r.MediaBytes()) != "top\nline1" {
		t.Fatalf("prepend %q", r.MediaBytes())
	}
	if msg := env.CallErr("update_drive_file", map[string]any{"file_id": "D1", "content": "x", "mode": "append"}); !strings.Contains(msg, "modify_doc_text") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("update_drive_file", map[string]any{"file_id": "D1", "content": "x", "source_format": "docx"}); !strings.Contains(msg, "only works for text formats") {
		t.Fatal(msg)
	}
}

func TestDeleteDriveFile(t *testing.T) {
	env, _ := newEnv(t)
	env.Fake.On("PATCH", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		if r.BodyMap()["trashed"] != true || r.Query.Get("supportsAllDrives") != "true" {
			t.Errorf("trash %s %s", r, r.Body)
		}
		return map[string]any{"id": r.Param("id"), "name": "old.txt", "mimeType": "text/plain", "trashed": true}
	})
	deleted := ""
	env.Fake.On("DELETE", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any { deleted = r.Param("id"); return nil })
	out := callMap(env, "delete_drive_file", map[string]any{"file_id": "T1"})
	if out["trashed"] != true || out["file"].(map[string]any)["trashed"] != true || deleted != "" {
		t.Fatalf("trash %v", out)
	}
	out = callMap(env, "delete_drive_file", map[string]any{"file_id": "https://drive.google.com/file/d/T2/view", "permanent": true})
	if out["deleted"] != true || deleted != "T2" {
		t.Fatalf("delete %v %s", out, deleted)
	}
}

func TestUploadLimits(t *testing.T) {
	if maxInlineUpload < 6_000_000 || maxInlineUpload*4/3 > bridge.MaxRPCRequestBytes-60<<10 {
		t.Fatalf("maxInlineUpload %d does not fit the %d-byte bridge request", maxInlineUpload, bridge.MaxRPCRequestBytes)
	}
	env, _ := newEnv(t)
	serveFiles(env, map[string]map[string]any{"T1": {"id": "T1", "name": "log.txt", "mimeType": "text/plain", "size": "5"}},
		map[string][]byte{"T1": []byte("hello")})
	recordUploads(env)

	big := strings.Repeat("x", maxInlineUpload+1)
	bigB64 := strings.Repeat("QUJD", maxInlineUpload/3+1) // decodes to maxInlineUpload+3 bytes
	for _, c := range []struct {
		tool string
		args map[string]any
		what string
	}{
		{"create_drive_file", map[string]any{"file_name": "a.txt", "content": big}, "content is 6.0 MB"},
		{"create_drive_file", map[string]any{"file_name": "a.bin", "base64_content": "data:application/octet-stream;base64," + bigB64}, "base64_content is 6.0 MB"},
		{"import_to_google_doc", map[string]any{"file_name": "a.md", "content": big}, "content is"},
		{"update_drive_file", map[string]any{"file_id": "T1", "base64_content": bigB64}, "base64_content is"},
	} {
		env.Fake.Reset()
		msg := env.CallErr(c.tool, c.args)
		if !strings.Contains(msg, c.what) || !strings.Contains(msg, "file_url") || !strings.Contains(msg, "49.0 MB") || !strings.Contains(msg, "8 MiB") {
			t.Errorf("%s: %s", c.tool, msg)
		}
		if n := len(env.Fake.Requests()); n != 0 {
			t.Errorf("%s: %d requests sent before the size check", c.tool, n)
		}
	}

	// Appending re-uploads the whole file, which must fit too.
	msg := env.CallErr("update_drive_file", map[string]any{"file_id": "T1", "mode": "append", "content": strings.Repeat("y", maxInlineUpload-2)})
	if !strings.Contains(msg, "after the append") || !strings.Contains(msg, "file_url") {
		t.Fatal(msg)
	}

	// The descriptions state the effective limits.
	for _, name := range []string{"create_drive_file", "update_drive_file", "import_to_google_doc", "import_to_google_slides"} {
		tool := env.Tool(name)
		if d := tool.Description; !strings.Contains(d, "about 6 MB") || !strings.Contains(d, "49 MB") || strings.Contains(d, "50 MB") {
			t.Errorf("%s description: %s", name, d)
		}
	}
}

func TestBase64SizeAndUploadErrors(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "QUJD": 3, "QUI=": 2, "QQ==": 1, "QUJD\nREVG\r\n": 6, "data:text/plain;base64,QUJDRA==": 4, "QUJDRA": 4} {
		if got := base64Size(in); got != want {
			t.Errorf("base64Size(%q) = %d, want %d", in, got, want)
		}
	}
	urlMedia, inline := &gapi.Media{URL: "https://example.com/big.zip"}, &gapi.Media{Data: "QUJD"}
	if msg := mcpText(uploadErr(bridge.GASError("too_large", "upload exceeds 49 MB"), urlMedia)); !strings.Contains(msg, "49.0 MB") || strings.Contains(msg, "ATTACHMENT_MAX_BYTES") {
		t.Error(msg)
	}
	if msg := mcpText(uploadErr(bridge.FetchError("the request to Apps Script is too large (%d bytes, limit %d)", 9<<20, 8<<20), inline)); !strings.Contains(msg, "file_url") {
		t.Error(msg)
	}
	if err := uploadErr(bridge.GASError("unavailable", "timeout"), urlMedia); !strings.Contains(mcpText(err), "temporarily unavailable") {
		t.Error(err)
	}
}

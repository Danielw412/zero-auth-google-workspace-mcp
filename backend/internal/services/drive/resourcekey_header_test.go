package drive

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

func TestResourceKeyHeaderIsSent(t *testing.T) {
	env := wstest.New(t)
	env.Fake.AllowUnmatched = true
	var got []string
	env.Fake.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		got = append(got, r.Headers[gapi.ResourceKeyHeader])
		if r.Download {
			return gapitest.Bytes([]byte("hello"), "text/plain", "")
		}
		return map[string]any{"id": r.Param("id"), "name": "notes.txt", "mimeType": "text/plain", "size": "5"}
	})
	env.Register(New(env.Deps))
	env.Call("get_drive_file_content", map[string]any{"file_id": "https://drive.google.com/file/d/F1/view?resourcekey=0-AbC_1"})
	if len(got) < 2 || got[0] != "F1/0-AbC_1" || got[len(got)-1] != "F1/0-AbC_1" {
		t.Fatalf("headers sent: %q", got)
	}
}

// keyedFiles are link-shared items that need resource keys.
var keyedFiles = map[string]map[string]any{
	"F1":  {"id": "F1", "name": "notes.txt", "mimeType": "text/plain", "size": "5", "parents": []string{"OLD"}},
	"DOC": {"id": "DOC", "name": "Handout", "mimeType": mDoc},
	"FD":  {"id": "FD", "name": "Class folder", "mimeType": mFolder},
	"FT":  {"id": "FT", "name": "Target folder", "mimeType": mFolder},
	"SCF": {"id": "SCF", "name": "Shortcut to folder", "mimeType": mShort,
		"shortcutDetails": map[string]any{"targetId": "FT", "targetMimeType": mFolder, "targetResourceKey": "0-ft"}},
	"F2": {"id": "F2", "name": "slides.pdf", "mimeType": "application/pdf"},
	"SC": {"id": "SC", "name": "Shortcut to slides", "mimeType": mShort,
		"shortcutDetails": map[string]any{"targetId": "F2", "targetMimeType": "application/pdf", "targetResourceKey": "0-f2"}},
	"PF": {"id": "PF", "name": "Poster.png", "mimeType": "image/png", "webViewLink": "https://drive.google.com/file/d/PF/view",
		"owners": []map[string]any{{"displayName": "Me", "emailAddress": "me@school.org"}},
		"permissions": []map[string]any{
			{"id": "o1", "type": "user", "role": "owner", "emailAddress": "me@school.org"},
			{"id": "a1", "type": "anyone", "role": "reader"},
			{"id": "u1", "type": "user", "role": "writer", "emailAddress": "bob@school.org"},
		}},
	"SDK": {"id": "SDK", "name": "Team notes", "mimeType": mDoc, "driveId": "DRV"},
}

const (
	f1Link  = "https://drive.google.com/file/d/F1/view?usp=sharing&resourcekey=0-k1"
	fdLink  = "https://drive.google.com/drive/folders/FD?resourcekey=0-fk"
	docLink = "https://docs.google.com/document/d/DOC/edit?resourcekey=0-dk"
	pfLink  = "https://drive.google.com/file/d/PF/view?resourcekey=0-pk"
	sdkLink = "https://docs.google.com/document/d/SDK/edit?resourcekey=0-sk"
)

// keyedEnv serves keyedFiles and accepts every write the Drive tools make.
func keyedEnv(t *testing.T) *wstest.Env {
	env, _ := newEnv(t)
	serveFiles(env, keyedFiles, map[string][]byte{"F1": []byte("hello")})
	meta := func(r *gapitest.Req) any {
		return map[string]any{"id": orDefault(r.Param("id"), "NEW"), "name": "x", "mimeType": "text/plain"}
	}
	env.Fake.On("GET", gapi.Drive, "/files/{id}/export", func(*gapitest.Req) any { return gapitest.Bytes([]byte("# Handout"), "text/markdown", "") })
	env.Fake.On("GET", gapi.Drive, "/files", func(*gapitest.Req) any { return map[string]any{"files": []any{}} })
	env.Fake.On("GET", gapi.Drive, "/files/{id}/permissions", func(r *gapitest.Req) any {
		return map[string]any{"permissions": keyedFiles[r.Param("id")]["permissions"]}
	})
	for _, api := range []string{gapi.Drive, gapi.DriveUpload} {
		env.Fake.On("PATCH", api, "/files/{id}", meta)
		env.Fake.On("POST", api, "/files", meta)
	}
	env.Fake.On("POST", gapi.Drive, "/files/{id}/copy", meta)
	env.Fake.On("DELETE", gapi.Drive, "/files/{id}", func(*gapitest.Req) any { return nil })
	perm := func(r *gapitest.Req) any {
		if r.Method == "DELETE" {
			return nil
		}
		return map[string]any{"id": "np", "type": "user", "role": "reader", "emailAddress": "a@school.org"}
	}
	env.Fake.On("POST", gapi.Drive, "/files/{id}/permissions", perm)
	env.Fake.On("PATCH", gapi.Drive, "/files/{id}/permissions/{pid}", perm)
	env.Fake.On("DELETE", gapi.Drive, "/files/{id}/permissions/{pid}", perm)
	return env
}

// wantKeys checks the resource-key header of each request with exactly this
// method, API and path, in order ("" = no header).
func wantKeys(t *testing.T, env *wstest.Env, method, api, path string, want ...string) {
	t.Helper()
	var got []string
	for _, r := range env.Fake.Requests() {
		if r.Method == method && r.API == api && r.Path == path {
			got = append(got, r.Headers[gapi.ResourceKeyHeader])
		}
	}
	if fmt.Sprintf("%q", got) != fmt.Sprintf("%q", want) {
		t.Errorf("%s %s %s sent resource keys %q, want %q", method, api, path, got, want)
	}
}

func TestResourceKeysReachFollowUpRequests(t *testing.T) {
	env := keyedEnv(t)
	call := func(tool string, args map[string]any) {
		t.Helper()
		env.Fake.Reset()
		callMap(env, tool, args)
	}

	// update_drive_file: the metadata PATCH carries the file's key and the new folder's.
	call("update_drive_file", map[string]any{"file_id": f1Link, "name": "new.txt", "add_parents": fdLink})
	wantKeys(t, env, "PATCH", gapi.Drive, "/files/F1", "F1/0-k1,FD/0-fk")
	// New content goes through the upload API, here into the keyed target of a folder shortcut.
	call("update_drive_file", map[string]any{"file_id": f1Link, "content": "new text", "add_parents": "SCF"})
	wantKeys(t, env, "PATCH", gapi.DriveUpload, "/files/F1", "F1/0-k1,FT/0-ft")
	if q := env.Fake.Find("PATCH", gapi.DriveUpload, "/files/F1")[0].Query; q.Get("addParents") != "FT" || q.Get("removeParents") != "OLD" {
		t.Errorf("upload query %v", q)
	}
	// Appending downloads the current text and uploads it again, both with the key.
	call("update_drive_file", map[string]any{"file_id": f1Link, "content": "more", "mode": "append"})
	wantKeys(t, env, "GET", gapi.Drive, "/files/F1", "F1/0-k1", "F1/0-k1")
	wantKeys(t, env, "PATCH", gapi.DriveUpload, "/files/F1", "F1/0-k1")
	// Removing a folder given by its keyed link.
	call("update_drive_file", map[string]any{"file_id": f1Link, "remove_parents": fdLink})
	wantKeys(t, env, "PATCH", gapi.Drive, "/files/F1", "F1/0-k1,FD/0-fk")

	// copy_drive_file: the source's key and the destination folder's; a shortcut's target key.
	call("copy_drive_file", map[string]any{"file_id": f1Link, "parent_folder_id": fdLink})
	wantKeys(t, env, "POST", gapi.Drive, "/files/F1/copy", "F1/0-k1,FD/0-fk")
	call("copy_drive_file", map[string]any{"file_id": "SC"})
	wantKeys(t, env, "POST", gapi.Drive, "/files/F2/copy", "F2/0-f2")

	// Creating in keyed folders (and the folder lookup itself), and a shortcut to a keyed file.
	call("create_drive_file", map[string]any{"file_name": "a.txt", "content": "hi", "folder_id": fdLink})
	wantKeys(t, env, "GET", gapi.Drive, "/files/FD", "FD/0-fk")
	wantKeys(t, env, "POST", gapi.DriveUpload, "/files", "FD/0-fk")
	call("create_drive_file", map[string]any{"file_name": "Empty doc", "mime_type": mDoc, "folder_id": "SCF"})
	wantKeys(t, env, "POST", gapi.Drive, "/files", "FT/0-ft")
	if p := env.Fake.Find("POST", gapi.Drive, "/files")[0].BodyMap()["parents"]; fmt.Sprint(p) != "[FT]" {
		t.Errorf("parents %v", p)
	}
	call("create_drive_file", map[string]any{"file_name": "Link", "shortcut_target_id": f1Link, "folder_id": fdLink})
	wantKeys(t, env, "POST", gapi.Drive, "/files", "F1/0-k1,FD/0-fk")
	call("create_drive_folder", map[string]any{"folder_name": "Sub", "parent_folder_id": fdLink})
	wantKeys(t, env, "POST", gapi.Drive, "/files", "FD/0-fk")
	call("import_to_google_doc", map[string]any{"file_name": "n.md", "content": "# hi", "folder_id": fdLink})
	wantKeys(t, env, "POST", gapi.DriveUpload, "/files", "FD/0-fk")

	// list_drive_items: the folder's metadata and its listing; through a shortcut, the target's key.
	call("list_drive_items", map[string]any{"folder_id": fdLink})
	wantKeys(t, env, "GET", gapi.Drive, "/files/FD", "FD/0-fk")
	wantKeys(t, env, "GET", gapi.Drive, "/files", "FD/0-fk")
	call("list_drive_items", map[string]any{"folder_id": "SCF"})
	wantKeys(t, env, "GET", gapi.Drive, "/files", "", "FT/0-ft")

	// Reading a keyed Google Doc: the export carries the key.
	call("get_drive_file_content", map[string]any{"file_id": docLink})
	wantKeys(t, env, "GET", gapi.Drive, "/files/DOC/export", "DOC/0-dk")

	// Sharing: permissions.list, grants, changes, removals and ownership transfers.
	call("get_drive_file_permissions", map[string]any{"file_id": sdkLink})
	wantKeys(t, env, "GET", gapi.Drive, "/files/SDK/permissions", "SDK/0-sk")
	call("get_drive_shareable_link", map[string]any{"file_id": sdkLink})
	wantKeys(t, env, "GET", gapi.Drive, "/files/SDK/permissions", "SDK/0-sk")
	call("manage_drive_access", map[string]any{"file_id": pfLink, "action": "grant", "share_with": "a@school.org", "send_notification": false})
	wantKeys(t, env, "POST", gapi.Drive, "/files/PF/permissions", "PF/0-pk")
	call("manage_drive_access", map[string]any{"file_id": pfLink, "action": "grant_batch",
		"recipients": `[{"email":"a@school.org"},{"email":"b@school.org"}]`})
	wantKeys(t, env, "POST", gapi.Drive, "/files/PF/permissions", "PF/0-pk", "PF/0-pk")
	call("manage_drive_access", map[string]any{"file_id": pfLink, "action": "update", "share_with": "bob@school.org", "role": "commenter"})
	wantKeys(t, env, "GET", gapi.Drive, "/files/PF/permissions", "PF/0-pk")
	wantKeys(t, env, "PATCH", gapi.Drive, "/files/PF/permissions/u1", "PF/0-pk")
	call("manage_drive_access", map[string]any{"file_id": pfLink, "action": "revoke", "permission_id": "u1"})
	wantKeys(t, env, "DELETE", gapi.Drive, "/files/PF/permissions/u1", "PF/0-pk")
	call("manage_drive_access", map[string]any{"file_id": pfLink, "action": "transfer_owner", "new_owner_email": "c@school.org"})
	wantKeys(t, env, "POST", gapi.Drive, "/files/PF/permissions", "PF/0-pk")
	call("set_drive_file_permissions", map[string]any{"file_id": pfLink, "link_sharing": "writer", "writers_can_share": false})
	wantKeys(t, env, "PATCH", gapi.Drive, "/files/PF", "PF/0-pk")
	wantKeys(t, env, "PATCH", gapi.Drive, "/files/PF/permissions/a1", "PF/0-pk")
	call("set_drive_file_permissions", map[string]any{"file_id": pfLink, "link_sharing": "off"})
	wantKeys(t, env, "DELETE", gapi.Drive, "/files/PF/permissions/a1", "PF/0-pk")

	// delete_drive_file, to the trash and for good.
	call("delete_drive_file", map[string]any{"file_id": f1Link})
	wantKeys(t, env, "PATCH", gapi.Drive, "/files/F1", "F1/0-k1")
	call("delete_drive_file", map[string]any{"file_id": f1Link, "permanent": true})
	wantKeys(t, env, "DELETE", gapi.Drive, "/files/F1", "F1/0-k1")
}

func TestKeyHeaders(t *testing.T) {
	a, b := itemRef{id: "A", key: "0-a"}, itemRef{id: "B", key: "0-b"}
	if h := keyHeaders(a, itemRef{id: "N"}, b, a); h[gapi.ResourceKeyHeader] != "A/0-a,B/0-b" {
		t.Errorf("header %v", h)
	}
	if h := keyHeaders(itemRef{id: "N"}, itemRef{id: "F.1", key: "0-x"}); h != nil {
		t.Errorf("no sendable key, got %v", h)
	}
	var many []itemRef
	for i := 0; i < maxResourceKeys+5; i++ {
		many = append(many, itemRef{id: fmt.Sprintf("F%d", i), key: "0-k"})
	}
	if n := strings.Count(keyHeaders(many...)[gapi.ResourceKeyHeader], ","); n != maxResourceKeys-1 {
		t.Errorf("%d pairs, want %d", n+1, maxResourceKeys)
	}
}

func TestKeyedNotFoundSaysWhetherTheKeyWasSent(t *testing.T) {
	notFound := &gapi.Error{API: gapi.Drive, Status: 404, Reason: "notFound", Message: "File not found: F1."}
	ref := itemRef{id: "F1", key: "0-k1"}

	sent := mcpText(keyedNotFound(notFound, ref, keyHeaders(ref, itemRef{id: "FD", key: "0-fk"})))
	if !strings.Contains(sent, "included its resource key (resourcekey=0-k1)") || !strings.Contains(sent, "deleted") ||
		!strings.Contains(sent, "not (or no longer) shared") || strings.Contains(sent, "did not include") {
		t.Errorf("key sent: %s", sent)
	}
	// Not sent: no header, or a header for other items only.
	for _, hdr := range []map[string]string{nil, keyHeaders(itemRef{id: "FD", key: "0-fk"})} {
		msg := mcpText(keyedNotFound(notFound, ref, hdr))
		if !strings.Contains(msg, "did not include the key") || strings.Contains(msg, "included its resource key") ||
			!strings.Contains(msg, "open https://drive.google.com/open?id=F1&resourcekey=0-k1 once") {
			t.Errorf("key not sent (%v): %s", hdr, msg)
		}
	}
	// Other errors, and 404s without a key, are unchanged.
	if err := keyedNotFound(notFound, itemRef{id: "F1"}, nil); err != error(notFound) {
		t.Errorf("no key: %v", err)
	}
	forbidden := &gapi.Error{API: gapi.Drive, Status: 403}
	if err := keyedNotFound(forbidden, ref, keyHeaders(ref)); !errors.Is(err, forbidden) {
		t.Errorf("403: %v", err)
	}

	// End to end: Google answers 404 to a request that carried the key.
	env, _ := newEnv(t)
	serveFiles(env, map[string]map[string]any{}, nil)
	msg := env.CallErr("get_drive_shareable_link", map[string]any{"file_id": f1Link})
	if !strings.Contains(msg, "included its resource key") || !strings.Contains(msg, f1Link) {
		t.Fatal(msg)
	}
	wantKeys(t, env, "GET", gapi.Drive, "/files/F1", "F1/0-k1")
}

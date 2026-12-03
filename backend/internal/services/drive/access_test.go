package drive

import (
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

var accessFiles = map[string]map[string]any{
	"P1": {"id": "P1", "name": "Poster.png", "mimeType": "image/png", "webViewLink": "https://drive.google.com/file/d/P1/view",
		"webContentLink": "https://drive.google.com/uc?id=P1", "shared": true, "size": "10", "createdTime": "2026-01-01T00:00:00Z",
		"owners":      []map[string]any{{"displayName": "Me", "emailAddress": "me@school.org"}},
		"sharingUser": map[string]any{"displayName": "Me", "emailAddress": "me@school.org"}, "writersCanShare": true,
		"permissions": []map[string]any{
			{"id": "o1", "type": "user", "role": "owner", "emailAddress": "me@school.org"},
			{"id": "anyoneWithLink", "type": "anyone", "role": "reader", "allowFileDiscovery": false},
		}},
	"Q1": {"id": "Q1", "name": "Private.doc", "mimeType": mDoc, "webViewLink": "https://docs.google.com/document/d/Q1/edit",
		"owners":      []map[string]any{{"displayName": "Me", "emailAddress": "me@school.org"}},
		"permissions": []map[string]any{{"id": "o1", "type": "user", "role": "owner", "emailAddress": "me@school.org"}}},
	"SD1": {"id": "SD1", "name": "Team plan", "mimeType": mDoc, "driveId": "DRV"},
}

func accessEnv(t *testing.T) *wstest.Env {
	env, _ := newEnv(t)
	serveFiles(env, accessFiles, nil)
	env.Fake.On("GET", gapi.Drive, "/files/{id}/permissions", func(r *gapitest.Req) any {
		if r.Query.Get("supportsAllDrives") != "true" {
			t.Errorf("permissions.list %v", r.Query)
		}
		switch r.Param("id") {
		case "SD1":
			return map[string]any{"permissions": []map[string]any{
				{"id": "g1", "type": "group", "role": "writer", "emailAddress": "staff@school.org", "permissionDetails": []map[string]any{{"inherited": true, "inheritedFrom": "DRV"}}},
				{"id": "d1", "type": "domain", "role": "reader", "domain": "school.org"},
			}}
		case "Q1":
			return map[string]any{"permissions": []map[string]any{
				{"id": "o1", "type": "user", "role": "owner", "emailAddress": "me@school.org"},
				{"id": "u2", "type": "user", "role": "reader", "emailAddress": "Bob@School.org"},
			}}
		}
		return map[string]any{"permissions": accessFiles[r.Param("id")]["permissions"]}
	})
	return env
}

func TestShareableLinkAndPermissions(t *testing.T) {
	env := accessEnv(t)
	out := callMap(env, "get_drive_shareable_link", map[string]any{"file_id": "P1"})
	if out["link_sharing"] != "reader" || out["shared"] != true || out["download_url"] != "https://drive.google.com/uc?id=P1" ||
		len(out["permissions"].([]any)) != 2 || out["note"] != nil {
		t.Fatalf("link %v", out)
	}
	perm := out["permissions"].([]any)[1].(map[string]any)
	if perm["permission_id"] != "anyoneWithLink" || perm["who"] != "anyone with the link" || perm["discoverable"] != false {
		t.Fatalf("perm %v", perm)
	}
	out = callMap(env, "get_drive_shareable_link", map[string]any{"file_id": "Q1"})
	if out["link_sharing"] != "off" || out["shared"] != false || out["note"] == nil {
		t.Fatalf("private %v", out)
	}
	env.Fake.Reset()
	out = callMap(env, "get_drive_file_permissions", map[string]any{"file_id": "SD1"})
	if n := len(env.Fake.Find("GET", gapi.Drive, "/files/SD1/permissions")); n != 1 {
		t.Fatalf("shared drive permissions listed %d times", n)
	}
	sharing := out["sharing"].(map[string]any)
	first := sharing["permissions"].([]any)[0].(map[string]any)
	if sharing["shared"] != true || sharing["permission_count"] != float64(2) || first["inherited_from"] != "DRV" || first["email"] != "staff@school.org" {
		t.Fatalf("shared drive sharing %v", sharing)
	}
	if owners := out["file"].(map[string]any)["owners"].([]any); owners[0] != "the shared drive DRV" {
		t.Fatalf("owners %v", owners)
	}
	out = callMap(env, "get_drive_file_permissions", map[string]any{"file_id": "P1"})
	f, sharing := out["file"].(map[string]any), out["sharing"].(map[string]any)
	if f["owners"].([]any)[0] != "Me <me@school.org>" || f["download_url"] == nil || f["created_time"] == nil ||
		sharing["shared_by"] != "Me <me@school.org>" || sharing["writers_can_share"] != true || sharing["link_sharing"] != "reader" {
		t.Fatalf("details %v", out)
	}
}

func TestCheckPublicAccess(t *testing.T) {
	env := accessEnv(t)
	env.Fake.On("GET", gapi.Drive, "/files", func(r *gapitest.Req) any {
		if r.Query.Get("q") == "name = 'Nothing' and trashed = false" {
			return map[string]any{"files": []any{}}
		}
		if r.Query.Get("q") != "name = 'Poster.png' and trashed = false" || r.Query.Get("pageSize") != "10" || r.Query.Get("corpora") != "allDrives" {
			t.Errorf("search %v", r.Query)
		}
		return map[string]any{"files": []map[string]any{{"id": "P1", "name": "Poster.png", "mimeType": "image/png"}, {"id": "P2", "name": "Poster.png", "mimeType": "image/png"}}}
	})
	out := callMap(env, "check_drive_file_public_access", map[string]any{"file_name": "Poster.png"})
	if out["public"] != true || out["image_url"] != "https://drive.google.com/uc?export=view&id=P1" || len(out["matches"].([]any)) != 2 {
		t.Fatalf("public %v", out)
	}
	if out := callMap(env, "check_drive_file_public_access", map[string]any{"file_name": "Nothing"}); out["found"] != false {
		t.Fatalf("missing %v", out)
	}
}

func TestManageDriveAccess(t *testing.T) {
	env := accessEnv(t)
	var created []*gapitest.Req
	env.Fake.On("POST", gapi.Drive, "/files/{id}/permissions", func(r *gapitest.Req) any {
		created = append(created, r)
		b := r.BodyMap()
		if b["emailAddress"] == "bad@school.org" {
			return gapitest.Error(400, "invalidSharingRequest", "Bad Request. User message: \"No Google account\"")
		}
		return map[string]any{"id": "new", "type": b["type"], "role": b["role"], "emailAddress": b["emailAddress"], "domain": b["domain"]}
	})
	var patched, deleted *gapitest.Req
	env.Fake.On("PATCH", gapi.Drive, "/files/{id}/permissions/{pid}", func(r *gapitest.Req) any {
		patched = r
		return map[string]any{"id": r.Param("pid"), "type": "user", "role": r.BodyMap()["role"], "emailAddress": "Bob@School.org"}
	})
	env.Fake.On("DELETE", gapi.Drive, "/files/{id}/permissions/{pid}", func(r *gapitest.Req) any { deleted = r; return nil })

	out := callMap(env, "manage_drive_access", map[string]any{"file_id": "Q1", "action": "grant", "share_with": "ann@school.org", "role": "writer",
		"email_message": "Please review", "expiration_time": "2026-12-31T00:00:00Z"})
	r := created[0]
	if b := r.BodyMap(); b["type"] != "user" || b["role"] != "writer" || b["emailAddress"] != "ann@school.org" || b["expirationTime"] != "2026-12-31T00:00:00Z" ||
		r.Query.Get("sendNotificationEmail") != "true" || r.Query.Get("emailMessage") != "Please review" {
		t.Fatalf("grant %s %s", r, r.Body)
	}
	if out["shared"] != true || out["permission"].(map[string]any)["email"] != "ann@school.org" {
		t.Fatalf("grant out %v", out)
	}
	callMap(env, "manage_drive_access", map[string]any{"file_id": "Q1", "action": "grant", "share_type": "anyone", "allow_file_discovery": false})
	if b := created[1].BodyMap(); b["type"] != "anyone" || b["role"] != "reader" || b["allowFileDiscovery"] != false || created[1].Query.Get("sendNotificationEmail") != "" {
		t.Fatalf("anyone %s %s", created[1], created[1].Body)
	}

	env.Fake.Reset()
	out = callMap(env, "manage_drive_access", map[string]any{"file_id": "Q1", "action": "grant_batch", "send_notification": false,
		"recipients": `[{"email":"a@school.org","role":"commenter"},{"email":"bad@school.org"},{"share_type":"domain","domain":"school.org"},{"email":"c@school.org","role":"owner"}]`})
	if calls := env.Fake.Calls(); len(calls) != 2 {
		t.Errorf("grant_batch took %d round trips, want 2", len(calls))
	}
	if out["succeeded"] != float64(2) || out["failed"] != float64(2) {
		t.Fatalf("batch %v", out)
	}
	results := out["results"].([]any)
	if !strings.Contains(results[1].(map[string]any)["error"].(string), "No Google account") || !strings.Contains(results[3].(map[string]any)["error"].(string), "role must be one of") {
		t.Fatalf("batch results %v", results)
	}
	if created[2].Query.Get("sendNotificationEmail") != "false" || created[4].BodyMap()["domain"] != "school.org" {
		t.Fatalf("batch requests %s / %s", created[2], created[4].Body)
	}
	for i, want := range []string{"shared", "failed", "shared", "invalid"} {
		if got := results[i].(map[string]any)["outcome"]; got != want {
			t.Errorf("result %d outcome %v, want %s", i, got, want)
		}
	}

	out = callMap(env, "manage_drive_access", map[string]any{"file_id": "Q1", "action": "update", "share_with": "bob@school.org", "role": "commenter"})
	if patched.Param("pid") != "u2" || patched.BodyMap()["role"] != "commenter" || out["updated"] != true {
		t.Fatalf("update %s %s", patched, patched.Body)
	}
	callMap(env, "manage_drive_access", map[string]any{"file_id": "Q1", "action": "update", "permission_id": "u2", "expiration_time": "2027-01-01T00:00:00Z"})
	if b := patched.BodyMap(); b["role"] != "reader" || b["expirationTime"] != "2027-01-01T00:00:00Z" {
		t.Fatalf("update expiration %s", patched.Body)
	}
	out = callMap(env, "manage_drive_access", map[string]any{"file_id": "P1", "action": "revoke", "share_with": "anyone"})
	if deleted.Param("pid") != "anyoneWithLink" || out["revoked"] != true {
		t.Fatalf("revoke %s %v", deleted, out)
	}
	if msg := env.CallErr("manage_drive_access", map[string]any{"file_id": "Q1", "action": "revoke", "permission_id": "zzz"}); !strings.Contains(msg, "u2 (Bob@School.org reader)") {
		t.Fatal(msg)
	}

	out = callMap(env, "manage_drive_access", map[string]any{"file_id": "Q1", "action": "transfer_owner", "new_owner_email": "boss@school.org", "move_to_new_owners_root": true})
	r = created[len(created)-1]
	if b := r.BodyMap(); b["role"] != "owner" || b["emailAddress"] != "boss@school.org" || r.Query.Get("transferOwnership") != "true" || r.Query.Get("moveToNewOwnersRoot") != "true" {
		t.Fatalf("transfer %s %s", r, r.Body)
	}
	if out["previous_owners"].([]any)[0] != "Me <me@school.org>" {
		t.Fatalf("transfer out %v", out)
	}

	for _, c := range []struct {
		args map[string]any
		msg  string
	}{
		{map[string]any{"file_id": "Q1", "action": "share"}, "action must be one of"},
		{map[string]any{"file_id": "Q1", "action": "grant", "share_with": "school.org"}, "needs an email address"},
		{map[string]any{"file_id": "Q1", "action": "grant", "share_type": "domain", "share_with": "a@b.c"}, "domain name"},
		{map[string]any{"file_id": "Q1", "action": "grant", "share_with": "a@b.c", "expiration_time": "tomorrow"}, "RFC 3339"},
		{map[string]any{"file_id": "Q1", "action": "grant_batch"}, "needs recipients"},
		{map[string]any{"file_id": "Q1", "action": "update", "permission_id": "u2"}, "role and/or expiration_time"},
		{map[string]any{"file_id": "Q1", "action": "revoke"}, "needs permission_id"},
		{map[string]any{"file_id": "Q1", "action": "transfer_owner"}, "new_owner_email"},
	} {
		if msg := env.CallErr("manage_drive_access", c.args); !strings.Contains(msg, c.msg) {
			t.Errorf("%v: %s", c.args, msg)
		}
	}
}

func TestSetDriveFilePermissions(t *testing.T) {
	env := accessEnv(t)
	var reqs []*gapitest.Req
	record := func(r *gapitest.Req) any { reqs = append(reqs, r); return map[string]any{"id": "x"} }
	env.Fake.On("PATCH", gapi.Drive, "/files/{id}", record)
	env.Fake.On("POST", gapi.Drive, "/files/{id}/permissions", record)
	env.Fake.On("PATCH", gapi.Drive, "/files/{id}/permissions/{pid}", record)
	env.Fake.On("DELETE", gapi.Drive, "/files/{id}/permissions/{pid}", func(r *gapitest.Req) any { reqs = append(reqs, r); return nil })

	env.Fake.Reset()
	out := callMap(env, "set_drive_file_permissions", map[string]any{"file_id": "Q1", "link_sharing": "reader", "writers_can_share": false})
	if len(env.Fake.Calls()) != 3 {
		t.Errorf("%d round trips, want 3 (metadata, then the restrictions, then link sharing)", len(env.Fake.Calls()))
	}
	if reqs[0].Method != "PATCH" || reqs[0].BodyMap()["writersCanShare"] != false ||
		reqs[1].Method != "POST" || reqs[1].BodyMap()["type"] != "anyone" || reqs[1].BodyMap()["role"] != "reader" || reqs[1].BodyMap()["allowFileDiscovery"] != false {
		t.Fatalf("requests %s %s / %s %s", reqs[0], reqs[0].Body, reqs[1], reqs[1].Body)
	}
	if len(out["changes"].([]any)) != 2 {
		t.Fatalf("changes %v", out)
	}
	callMap(env, "set_drive_file_permissions", map[string]any{"file_id": "P1", "link_sharing": "writer"})
	if r := reqs[2]; r.Method != "PATCH" || r.Param("pid") != "anyoneWithLink" || r.BodyMap()["role"] != "writer" {
		t.Fatalf("update link %s %s", r, r.Body)
	}
	callMap(env, "set_drive_file_permissions", map[string]any{"file_id": "P1", "link_sharing": "off"})
	if r := reqs[3]; r.Method != "DELETE" || r.Param("pid") != "anyoneWithLink" {
		t.Fatalf("off %s", r)
	}
	out = callMap(env, "set_drive_file_permissions", map[string]any{"file_id": "P1", "link_sharing": "reader"})
	if len(reqs) != 4 || !strings.Contains(out["changes"].([]any)[0].(string), "already") {
		t.Fatalf("no-op %v", out)
	}
	if msg := env.CallErr("set_drive_file_permissions", map[string]any{"file_id": "P1"}); !strings.Contains(msg, "at least one") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("set_drive_file_permissions", map[string]any{"file_id": "P1", "link_sharing": "public"}); !strings.Contains(msg, "link_sharing must be one of") {
		t.Fatal(msg)
	}
}

package contacts

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

var rivera = map[string]any{
	"resourceName": "people/c1", "etag": "e1",
	"metadata": map[string]any{"sources": []any{map[string]any{"type": "CONTACT", "id": "c1", "etag": "se1"},
		map[string]any{"type": "PROFILE", "id": "p1", "etag": "pe"}}},
	"names":          []any{map[string]any{"displayName": "Ana M. Rivera", "givenName": "Ana", "middleName": "M.", "familyName": "Rivera"}},
	"emailAddresses": []any{map[string]any{"value": "arivera@school.org", "type": "work"}},
	"phoneNumbers":   []any{map[string]any{"value": "(555) 010-2000", "canonicalForm": "+15550102000", "type": "mobile"}},
	"birthdays":      []any{map[string]any{"date": map[string]any{"month": 3, "day": 9}}},
}

func TestSearchAllSources(t *testing.T) {
	env := wstest.New(t)
	warmed := false
	env.Fake.On("GET", gapi.People, "/people:searchContacts", func(r *gapitest.Req) any {
		if r.Query.Get("query") == "" {
			warmed = true
			return map[string]any{}
		}
		if !warmed {
			t.Error("search before warmup")
		}
		return map[string]any{"results": []any{map[string]any{"person": rivera}}}
	})
	env.Fake.On("GET", gapi.People, "/otherContacts:search", func(r *gapitest.Req) any {
		return map[string]any{"results": []any{map[string]any{"person": map[string]any{"resourceName": "otherContacts/c9",
			"emailAddresses": []any{map[string]any{"value": "coach@school.org"}}}}}}
	})
	env.Fake.On("GET", gapi.People, "/people:searchDirectoryPeople", func(r *gapitest.Req) any {
		return gapitest.Error(403, "PERMISSION_DENIED", "Must be a G Suite domain user.")
	})
	env.Register(New(env.Deps))
	var out map[string]any
	env.CallJSON("search_contacts", map[string]any{"query": "rivera"}, &out)
	if out["count"] != 2.0 || out["contacts"].([]any)[0].(map[string]any)["emails"].([]any)[0] != "arivera@school.org (work)" {
		t.Fatalf("got %v", out)
	}
	if out["other"].([]any)[0].(map[string]any)["contact_id"] != "c9" || !strings.Contains(out["unavailable"].([]any)[0].(string), "directory: Must be") {
		t.Fatalf("other/directory %v", out)
	}
	if calls := env.Fake.Calls(); len(calls) != 1 {
		t.Fatalf("search used %d round trips", len(calls))
	}
	if msg := env.CallErr("search_contacts", map[string]any{"query": "x", "source": "directory"}); !strings.Contains(msg, "HTTP 403") {
		t.Fatal(msg)
	}
}

func TestGetAndUpdateMergeModes(t *testing.T) {
	env := wstest.New(t)
	env.Fake.On("GET", gapi.People, "/people/{id}", func(r *gapitest.Req) any { return rivera })
	var patched map[string]any
	env.Fake.On("PATCH", gapi.People, "/people/{call}", func(r *gapitest.Req) any {
		if r.Param("call") != "c1:updateContact" {
			t.Errorf("path %s", r.Path)
		}
		patched = r.BodyMap()
		patched["mask"] = r.Query.Get("updatePersonFields")
		return rivera
	})
	env.Register(New(env.Deps))
	var c map[string]any
	env.CallJSON("get_contact", map[string]any{"contact_id": "people/c1"}, &c)
	if c["birthday"] != "--03-09" || c["given_name"] != "Ana" {
		t.Fatalf("get %v", c)
	}

	// merge: the same number in another format is not added twice.
	env.CallJSON("manage_contact", map[string]any{"action": "update", "contact_id": "c1",
		"phones": []any{map[string]any{"number": "+1 555 010 2000"}, map[string]any{"number": "555-0199", "type": "home"}},
		"emails": []any{map[string]any{"address": "ARIVERA@school.org"}}, "emails_mode": "remove",
		"given_name": "Anna", "birthday": "2009-03-09"}, nil)
	phones := patched["phoneNumbers"].([]any)
	if len(phones) != 2 || patched["etag"] != "e1" || len(patched["emailAddresses"].([]any)) != 0 {
		t.Fatalf("patch %v", patched)
	}
	if patched["mask"] != "birthdays,emailAddresses,names,phoneNumbers" {
		t.Fatalf("mask %v", patched["mask"])
	}
	if n := patched["names"].([]any)[0].(map[string]any); n["givenName"] != "Anna" || n["familyName"] != "Rivera" || n["middleName"] != "M." {
		t.Fatalf("names %v", n)
	}
	srcs := patched["metadata"].(map[string]any)["sources"].([]any)
	if len(srcs) != 1 || srcs[0].(map[string]any)["etag"] != "se1" {
		t.Fatalf("update must carry the CONTACT source etag: %v", patched["metadata"])
	}
	if msg := env.CallErr("get_contact", map[string]any{"contact_id": "otherContacts/c9"}); !strings.Contains(msg, "search_contacts results") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_contact", map[string]any{"action": "update", "contact_id": "c1", "birthday": "March 9"}); !strings.Contains(msg, "YYYY-MM-DD") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_contact", map[string]any{"action": "create"}); !strings.Contains(msg, "at least a name") {
		t.Fatal(msg)
	}
}

func TestBatchAndGroups(t *testing.T) {
	env := wstest.New(t)
	env.Fake.On("POST", gapi.People, "/people:batchCreateContacts", func(r *gapitest.Req) any {
		var b struct {
			Contacts []map[string]any `json:"contacts"`
		}
		_ = r.Decode(&b)
		if len(b.Contacts) != 2 {
			t.Errorf("batch create %s", r.Body)
		}
		return map[string]any{"createdPeople": []any{map[string]any{"person": rivera}, map[string]any{"person": rivera}}}
	})
	env.Fake.On("GET", gapi.People, "/people:batchGet", func(r *gapitest.Req) any {
		var out []any
		for _, n := range r.Query["resourceNames"] {
			out = append(out, map[string]any{"requestedResourceName": n, "person": rivera})
		}
		return map[string]any{"responses": out}
	})
	env.Fake.On("POST", gapi.People, "/people:batchUpdateContacts", func(r *gapitest.Req) any {
		b := r.BodyMap()
		if b["updateMask"] != "emailAddresses,organizations" {
			t.Errorf("mask %v", b["updateMask"])
		}
		c2 := b["contacts"].(map[string]any)["people/c2"].(map[string]any)
		if c2["emailAddresses"] == nil {
			t.Errorf("c2 keeps its emails: %v", c2)
		}
		return map[string]any{"updateResult": map[string]any{"people/c1": map[string]any{"person": rivera}}}
	})
	env.Fake.On("GET", gapi.People, "/contactGroups/{id}", func(r *gapitest.Req) any {
		return map[string]any{"resourceName": "contactGroups/g1", "name": "Robotics", "etag": "ge", "memberCount": 1, "memberResourceNames": []string{"people/c1"}}
	})
	env.Fake.On("PUT", gapi.People, "/contactGroups/{id}", func(r *gapitest.Req) any {
		g := r.BodyMap()["contactGroup"].(map[string]any)
		if g["etag"] != "ge" {
			t.Errorf("etag %v", g)
		}
		return map[string]any{"resourceName": "contactGroups/g1", "name": g["name"]}
	})
	env.Fake.On("POST", gapi.People, "/contactGroups/{id}/members:modify", func(r *gapitest.Req) any {
		return map[string]any{"notFoundResourceNames": []string{"people/zz"}}
	})
	env.Register(New(env.Deps))

	var out map[string]any
	env.CallJSON("manage_contacts_batch", map[string]any{"action": "create", "contacts": []any{
		map[string]any{"given_name": "A", "email": "a@x.org"}, map[string]any{"given_name": "B", "phone": "555"}}}, &out)
	if out["created"] != 2.0 {
		t.Fatalf("create %v", out)
	}
	env.CallJSON("manage_contacts_batch", map[string]any{"action": "update", "updates": []any{
		map[string]any{"contact_id": "c1", "organization": "Robotics Club"}, map[string]any{"contact_id": "c2", "email": "b@x.org"}}}, &out)
	if msg := env.CallErr("manage_contacts_batch", map[string]any{"action": "create", "contacts": []any{map[string]any{"nme": "typo"}}}); !strings.Contains(msg, "invalid contact") {
		t.Fatal(msg)
	}
	env.CallJSON("get_contact_group", map[string]any{"group_id": "g1"}, &out)
	if out["name"] != "Robotics" || len(out["members"].([]any)) != 1 {
		t.Fatalf("group %v", out)
	}
	env.CallJSON("manage_contact_group", map[string]any{"action": "update", "group_id": "contactGroups/g1", "name": "Robots"}, &out)
	env.CallJSON("manage_contact_group", map[string]any{"action": "modify_members", "group_id": "g1", "add_contact_ids": "c1,zz"}, &out)
	if out["not_found"].([]any)[0] != "people/zz" {
		t.Fatalf("modify %v", out)
	}
}

func TestBatchGetIsChunkedForAppsScriptURLs(t *testing.T) {
	env := wstest.New(t)
	gets := 0
	env.Fake.On("GET", gapi.People, "/people:batchGet", func(r *gapitest.Req) any {
		gets++
		if n := len(r.Query.Encode()); n > 1700 {
			t.Errorf("query of %d bytes", n)
		}
		var out []any
		for _, n := range r.Query["resourceNames"] {
			out = append(out, map[string]any{"requestedResourceName": n, "person": map[string]any{"resourceName": n, "etag": "e"}})
		}
		return map[string]any{"responses": out}
	})
	env.Fake.On("POST", gapi.People, "/people:batchUpdateContacts", func(r *gapitest.Req) any {
		return map[string]any{"updateResult": map[string]any{}}
	})
	env.Register(New(env.Deps))
	var ups []any
	for i := 0; i < 200; i++ {
		ups = append(ups, map[string]any{"contact_id": fmt.Sprintf("c%030d", i), "notes": "x"})
	}
	env.CallJSON("manage_contacts_batch", map[string]any{"action": "update", "updates": ups}, nil)
	if gets < 4 || len(env.Fake.Calls()) != 2 {
		t.Fatalf("%d GETs in %d bridge calls", gets, len(env.Fake.Calls()))
	}
	if got := rnPath("people/c%2F1"); got != "/people/c%252F1" {
		t.Fatalf("rnPath %s", got)
	}
}

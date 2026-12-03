package gmail

import (
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

func settingsEnv(t *testing.T) *wstest.Env {
	env := wstest.New(t)
	env.Fake.On("GET", gapi.Gmail, "/labels", func(r *gapitest.Req) any {
		return map[string]any{"labels": []map[string]any{
			{"id": "INBOX", "name": "INBOX", "type": "system"},
			{"id": "Label_7", "name": "Clubs/Robotics", "type": "user"},
		}}
	})
	env.Register(New(env.Deps))
	return env
}

func TestFilterCreateResolvesLabelNames(t *testing.T) {
	env := settingsEnv(t)
	env.Fake.On("POST", gapi.Gmail, "/settings/filters", func(r *gapitest.Req) any {
		var body struct {
			Action struct {
				Add    []string `json:"addLabelIds"`
				Remove []string `json:"removeLabelIds"`
			} `json:"action"`
		}
		_ = r.Decode(&body)
		if strings.Join(body.Action.Add, ",") != "Label_7" || strings.Join(body.Action.Remove, ",") != "INBOX" {
			t.Errorf("filter body %s", r.Body)
		}
		return map[string]any{"id": "F1", "criteria": map[string]any{"from": "robotics@school.org"}, "action": map[string]any{"addLabelIds": []string{"Label_7"}}}
	})
	var out struct {
		Filter struct {
			Action map[string]any `json:"action"`
		} `json:"filter"`
	}
	env.CallJSON("manage_gmail_filter", map[string]any{"action": "create", "criteria": map[string]any{"from": "robotics@school.org"},
		"filter_action": `{"addLabelIds":["clubs/robotics"],"removeLabelIds":"INBOX"}`}, &out)
	if names := out.Filter.Action["addLabels"].([]any); names[0] != "Clubs/Robotics" {
		t.Fatalf("got %+v", out)
	}
	if msg := env.CallErr("manage_gmail_filter", map[string]any{"action": "create", "criteria": map[string]any{"from": "x"},
		"filter_action": map[string]any{"addLabelIds": []string{"Nope"}}}); !strings.Contains(msg, `no Gmail label named or with ID "Nope"`) {
		t.Fatal(msg)
	}
}

func TestFilterUpdateAndApply(t *testing.T) {
	env := settingsEnv(t)
	env.Fake.On("GET", gapi.Gmail, "/settings/filters/{id}", func(r *gapitest.Req) any {
		return map[string]any{"id": r.Param("id"), "criteria": map[string]any{"from": "news@x.org", "subject": "weekly digest"},
			"action": map[string]any{"addLabelIds": []string{"Label_7"}, "removeLabelIds": []string{"INBOX"}}}
	})
	env.Fake.On("POST", gapi.Gmail, "/settings/filters", func(r *gapitest.Req) any {
		return map[string]any{"id": "F2", "criteria": r.BodyMap()["criteria"], "action": r.BodyMap()["action"]}
	})
	env.Fake.On("DELETE", gapi.Gmail, "/settings/filters/{id}", func(r *gapitest.Req) any { return nil })
	pages := 0
	env.Fake.On("GET", gapi.Gmail, "/messages", func(r *gapitest.Req) any {
		if r.Query.Get("q") != `from:news@x.org subject:"weekly digest"` {
			t.Errorf("query %q", r.Query.Get("q"))
		}
		pages++
		if r.Query.Get("pageToken") == "" {
			return map[string]any{"messages": []map[string]any{{"id": "m1"}, {"id": "m2"}}, "nextPageToken": "t2"}
		}
		return map[string]any{"messages": []map[string]any{{"id": "m3"}}}
	})
	var modified []string
	env.Fake.On("POST", gapi.Gmail, "/messages/batchModify", func(r *gapitest.Req) any {
		var b struct {
			IDs []string `json:"ids"`
		}
		_ = r.Decode(&b)
		modified = append(modified, b.IDs...)
		return nil
	})
	var up map[string]any
	env.CallJSON("manage_gmail_filter", map[string]any{"action": "update", "filter_id": "F1", "criteria": map[string]any{"from": "a@b.c"}}, &up)
	if up["new_filter_id"] != "F2" || up["action"].(map[string]any)["removeLabelIds"] == nil {
		t.Fatalf("update %v", up)
	}

	var dry map[string]any
	env.CallJSON("manage_gmail_filter", map[string]any{"action": "apply", "filter_id": "F1", "dry_run": true}, &dry)
	if dry["matched"] != 3.0 || dry["applied"] != 0.0 || len(modified) != 0 {
		t.Fatalf("dry run %v %v", dry, modified)
	}
	var applied map[string]any
	env.CallJSON("manage_gmail_filter", map[string]any{"action": "apply", "filter_id": "F1", "max_messages": 2}, &applied)
	if applied["applied"] != 2.0 || applied["truncated"] != true || strings.Join(modified, ",") != "m1,m2" {
		t.Fatalf("apply %v %v", applied, modified)
	}
	if q, _ := filterQuery(map[string]any{"from": "a@x.org OR b@x.org", "subject": "Q&A", "excludeChats": true}); q != "from:(a@x.org OR b@x.org) subject:Q&A -in:chats" {
		t.Fatalf("query %q", q)
	}
	if msg := env.CallErr("manage_gmail_filter", map[string]any{"action": "apply", "criteria": map[string]any{"excludeChats": true},
		"filter_action": map[string]any{"addLabelIds": []string{"INBOX"}}}); !strings.Contains(msg, "empty search query") {
		t.Fatal(msg)
	}
}

func TestManageLabelAndVacation(t *testing.T) {
	env := settingsEnv(t)
	env.Fake.On("POST", gapi.Gmail, "/labels", func(r *gapitest.Req) any {
		return map[string]any{"id": "Label_9", "name": r.BodyMap()["name"]}
	})
	env.Fake.On("PATCH", gapi.Gmail, "/labels/{id}", func(r *gapitest.Req) any {
		if r.Param("id") != "Label_7" || r.BodyMap()["name"] != "Clubs/Chess" {
			t.Errorf("patch %s %s", r, r.Body)
		}
		return map[string]any{"id": "Label_7", "name": "Clubs/Chess"}
	})
	env.Fake.On("PUT", gapi.Gmail, "/settings/vacation", func(r *gapitest.Req) any {
		b := r.BodyMap()
		if b["enableAutoReply"] == true && (b["responseSubject"] != "Away" || b["endTime"] == nil) {
			t.Errorf("vacation %s", r.Body)
		}
		return b
	})
	var out map[string]any
	env.CallJSON("manage_gmail_label", map[string]any{"action": "create", "name": "Clubs/Debate"}, &out)
	if out["label_id"] != "Label_9" {
		t.Fatalf("create %v", out)
	}
	env.CallJSON("manage_gmail_label", map[string]any{"action": "update", "name": "clubs/robotics", "new_name": "Clubs/Chess"}, &out)
	if msg := env.CallErr("manage_gmail_label", map[string]any{"action": "delete", "label_id": "INBOX"}); !strings.Contains(msg, "system label") {
		t.Fatal(msg)
	}
	env.CallJSON("manage_vacation_responder", map[string]any{"action": "enable", "subject": "Away", "body": "Back Monday", "end_time": "2026-10-20T08:00:00Z"}, &out)
	if out["enabled"] != true {
		t.Fatalf("vacation %v", out)
	}
}

func TestSettingsToolsHiddenWhenReadOnly(t *testing.T) {
	env := wstest.New(t, wstest.ReadOnly)
	env.Register(New(env.Deps))
	names := strings.Join(env.ToolNames(), ",")
	if !strings.Contains(names, "list_gmail_filters") || strings.Contains(names, "manage_gmail_filter") || strings.Contains(names, "send_email") {
		t.Fatalf("read-only tools: %s", names)
	}
}

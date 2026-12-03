package forms

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/bridge"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

const formID1 = "1FAIpQLSf_abcdefghijklmnopqrstuvwxyz012345"

func TestFormsTools(t *testing.T) {
	env := wstest.New(t)
	var got = map[string]map[string]any{}
	record := func(name string, out any) func(json.RawMessage) (any, error) {
		return func(p json.RawMessage) (any, error) {
			var m map[string]any
			_ = json.Unmarshal(p, &m)
			got[name] = m
			return out, nil
		}
	}
	env.Fake.OnRPC("forms.get", record("get", map[string]any{"formId": formID1, "title": "Quiz", "isQuiz": true,
		"items": []any{map[string]any{"itemId": 11, "type": "MULTIPLE_CHOICE", "choices": []any{map[string]any{"value": "A", "correct": true}}}}}))
	env.Fake.OnRPC("forms.create", record("create", map[string]any{"formId": formID1, "editUrl": "https://docs.google.com/forms/d/x/edit"}))
	env.Fake.OnRPC("forms.list_responses", record("list", map[string]any{"total": 30, "nextOffset": 25, "responses": []any{}}))
	env.Fake.OnRPC("forms.batch_update", record("batch", map[string]any{"replies": []any{map[string]any{"createItem": map[string]any{"itemId": 12}}}}))
	env.Fake.OnRPC("forms.set_publish_settings", record("publish", map[string]any{"acceptingResponses": false}))
	env.Register(New(env.Deps))

	var form map[string]any
	env.CallJSON("get_form", map[string]any{"form_id": "https://docs.google.com/forms/d/" + formID1 + "/edit"}, &form)
	if got["get"]["formId"] != formID1 || form["is_quiz"] != true || form["items"].([]any)[0].(map[string]any)["item_id"] != 11.0 {
		t.Fatalf("get: %v / %v", got["get"], form)
	}
	env.CallJSON("create_form", map[string]any{"title": "Exit ticket"}, &form)
	if form["created"] != true || form["edit_url"] == nil || got["create"]["title"] != "Exit ticket" {
		t.Fatalf("create: %v", form)
	}
	env.CallJSON("list_form_responses", map[string]any{"form_id": formID1, "page_size": 500, "offset": 0}, &form)
	if got["list"]["pageSize"] != 200.0 || form["next_offset"] != 25.0 {
		t.Fatalf("list: %v %v", got["list"], form)
	}
	env.CallJSON("batch_update_form", map[string]any{"form_id": formID1, "requests": `[{"createItem":{"item":{"title":"Q1","questionItem":{"question":{"textQuestion":{}}}},"location":{"index":0}}}]`}, &form)
	if reqs := got["batch"]["requests"].([]any); len(reqs) != 1 {
		t.Fatalf("batch: %v", got["batch"])
	}
	env.CallJSON("set_publish_settings", map[string]any{"form_id": formID1, "is_accepting_responses": false}, &form)
	if _, ok := got["publish"]["isPublished"]; ok || got["publish"]["isAcceptingResponses"] != false {
		t.Fatalf("publish: %v", got["publish"])
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"batch_update_form", map[string]any{"form_id": formID1, "requests": []any{map[string]any{"createItem": map[string]any{}, "deleteItem": map[string]any{}}}}, "exactly one"},
		{"batch_update_form", map[string]any{"form_id": formID1, "requests": []any{map[string]any{"updatePublishSettings": map[string]any{}}}}, "not supported"},
		{"set_publish_settings", map[string]any{"form_id": formID1}, "give is_published"},
		{"get_form", map[string]any{"form_id": "https://docs.google.com/forms/d/e/1FAIpQLSexample/viewform"}, "responder link"},
	} {
		if msg := env.CallErr(c.tool, c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%s: %s", c.tool, msg)
		}
	}
}

func TestMissingFormsModule(t *testing.T) {
	env := wstest.New(t)
	env.Register(New(env.Deps))
	if msg := env.CallErr("get_form", map[string]any{"form_id": formID1}); !strings.Contains(msg, "add apps-script/Forms.gs") {
		t.Fatal(msg)
	}
	_ = bridge.ErrNotFound
}

func TestSnake(t *testing.T) {
	in := map[string]any{"formId": "x", "items": []any{map[string]any{"itemId": 1, "lowLabel": "a"}}}
	out := snake(in).(map[string]any)
	if out["form_id"] != "x" || out["items"].([]any)[0].(map[string]any)["low_label"] != "a" {
		t.Fatalf("%v", out)
	}
}

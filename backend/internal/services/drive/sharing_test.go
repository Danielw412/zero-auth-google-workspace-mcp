package drive

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/bridge"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

// notCompleted wraps the fake bridge and replaces the batch answers for the
// requests swap selects with the raw wire answer it returns ("" keeps the
// fake's): the request still reached the fake, as it may have reached Google.
type notCompleted struct {
	*gapitest.Fake
	swap func(method, path string) string
}

// Wire answers Apps Script gives for a batch item with status 0.
const (
	timeoutWire  = `{"status":0,"error":"not completed: Exception: Timeout"}`
	tooLargeWire = `{"status":0,"error":"response too large to return","httpStatus":200}`
)

// answerIf returns wire for the requests pred selects.
func answerIf(wire string, pred func(method, path string) bool) func(method, path string) string {
	return func(method, path string) string {
		if pred(method, path) {
			return wire
		}
		return ""
	}
}

func (n *notCompleted) Call(ctx context.Context, method string, params any, maxBytes int64) (*bridge.RPCResult, error) {
	res, err := n.Fake.Call(ctx, method, params, maxBytes)
	if err != nil || method != gapi.MethodRequest {
		return res, err
	}
	raw, err := bridge.MarshalParams(params)
	if err != nil {
		return nil, err
	}
	var p struct {
		Requests []struct{ Method, Path string } `json:"requests"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Requests) == 0 {
		return res, err
	}
	var w struct {
		Responses []json.RawMessage `json:"responses"`
	}
	if err := json.Unmarshal(res.Result, &w); err != nil {
		return nil, err
	}
	for i, r := range p.Requests {
		if wire := n.swap(r.Method, r.Path); wire != "" {
			w.Responses[i] = json.RawMessage(wire)
		}
	}
	b, err := json.Marshal(w)
	return &bridge.RPCResult{Result: b}, err
}

// sharingEnv serves accessFiles and records sharing changes; patchFile and
// postPerm answer metadata PATCHes and permission POSTs (nil = success), and
// swap replaces batch answers (see notCompleted).
func sharingEnv(t *testing.T, patchFile, postPerm func(*gapitest.Req) any, swap func(method, path string) string) (*wstest.Env, *[]*gapitest.Req) {
	env := wstest.New(t)
	if swap != nil {
		env.Deps.RPC = &notCompleted{Fake: env.Fake, swap: swap}
	}
	env.Register(New(env.Deps))
	serveFiles(env, accessFiles, nil)
	var writes []*gapitest.Req
	answer := func(h func(*gapitest.Req) any) gapitest.Handler {
		return func(r *gapitest.Req) any {
			writes = append(writes, r)
			if h != nil {
				return h(r)
			}
			if r.Method == "DELETE" {
				return nil
			}
			return map[string]any{"id": "x", "type": "anyone", "role": "reader"}
		}
	}
	env.Fake.On("PATCH", gapi.Drive, "/files/{id}", answer(patchFile))
	env.Fake.On("POST", gapi.Drive, "/files/{id}/permissions", answer(postPerm))
	env.Fake.On("PATCH", gapi.Drive, "/files/{id}/permissions/{pid}", answer(nil))
	env.Fake.On("DELETE", gapi.Drive, "/files/{id}/permissions/{pid}", answer(nil))
	return env, &writes
}

func errJSON(t *testing.T, env *wstest.Env, tool string, args map[string]any) map[string]any {
	t.Helper()
	return decode(t, env.CallErr(tool, args))
}

func stepOutcomes(out map[string]any) []string {
	var got []string
	for _, s := range out["steps"].([]any) {
		got = append(got, s.(map[string]any)["outcome"].(string))
	}
	return got
}

func TestSetPermissionsRestrictionsGateLinkSharing(t *testing.T) {
	refuse := func(*gapitest.Req) any {
		return gapitest.Error(403, "insufficientFilePermissions", "The user does not have sufficient permissions for this file.")
	}

	// The restrictions fail: the file must not be made public.
	env, writes := sharingEnv(t, refuse, nil, nil)
	out := errJSON(t, env, "set_drive_file_permissions", map[string]any{"file_id": "Q1", "link_sharing": "reader", "copy_requires_writer_permission": true})
	if n := len(env.Fake.Find("POST", gapi.Drive, "/files/Q1/permissions")); n != 0 {
		t.Fatalf("anyone permission created although the restrictions failed (%d POSTs)", n)
	}
	if len(*writes) != 1 || (*writes)[0].Method != "PATCH" {
		t.Fatalf("writes %v", *writes)
	}
	if got := strings.Join(stepOutcomes(out), ","); got != "failed,not_sent" || out["applied_steps"] != float64(0) ||
		!strings.Contains(out["error"].(string), "not made") || !strings.Contains(out["steps"].([]any)[0].(map[string]any)["error"].(string), "HTTP 403") {
		t.Fatalf("restrictions failed: %v", out)
	}

	// Their outcome is unknown (status 0): still no public link, and the unknown step is reported.
	env, writes = sharingEnv(t, nil, nil, answerIf(timeoutWire, func(method, path string) bool { return method == "PATCH" && path == "/files/Q1" }))
	out = errJSON(t, env, "set_drive_file_permissions", map[string]any{"file_id": "Q1", "link_sharing": "writer", "writers_can_share": false})
	if len(*writes) != 1 || strings.Join(stepOutcomes(out), ",") != "unknown,not_sent" ||
		!strings.Contains(out["steps"].([]any)[0].(map[string]any)["error"].(string), "may or may not have been applied") {
		t.Fatalf("unknown restrictions: %v / %v", out, *writes)
	}

	// Turning link sharing off only removes access: it still happens, and both outcomes are reported.
	env, writes = sharingEnv(t, refuse, nil, nil)
	out = errJSON(t, env, "set_drive_file_permissions", map[string]any{"file_id": "P1", "link_sharing": "off", "writers_can_share": false})
	if len(*writes) != 2 || (*writes)[1].Method != "DELETE" || strings.Join(stepOutcomes(out), ",") != "failed,done" ||
		out["applied_steps"] != float64(1) || !strings.Contains(out["error"].(string), "Only part") {
		t.Fatalf("narrowing: %v / %v", out, *writes)
	}

	// The restrictions work but the link change does not complete: reported as unknown, not as success.
	env, _ = sharingEnv(t, nil, nil, answerIf(timeoutWire, func(method, path string) bool { return method == "POST" }))
	out = errJSON(t, env, "set_drive_file_permissions", map[string]any{"file_id": "Q1", "link_sharing": "reader", "writers_can_share": false})
	if strings.Join(stepOutcomes(out), ",") != "done,unknown" || !strings.Contains(out["next_step"].(string), "get_drive_file_permissions") {
		t.Fatalf("unknown link change: %v", out)
	}
	if n := len(env.Fake.Calls()); n != 3 {
		t.Errorf("%d round trips, want 3", n)
	}

	// A single change Google refuses keeps Google's own error.
	env, _ = sharingEnv(t, refuse, nil, nil)
	if msg := env.CallErr("set_drive_file_permissions", map[string]any{"file_id": "Q1", "writers_can_share": false}); !strings.Contains(msg, "HTTP 403") {
		t.Fatal(msg)
	}
}

func TestGrantBatchReportsEveryOutcome(t *testing.T) {
	posts := 0
	env, _ := sharingEnv(t, nil, func(r *gapitest.Req) any {
		return map[string]any{"id": "p-" + r.BodyMap()["emailAddress"].(string), "type": "user", "role": "reader", "emailAddress": r.BodyMap()["emailAddress"]}
	}, answerIf(timeoutWire, func(method, path string) bool { // the second recipient's request does not complete
		if method == "POST" {
			posts++
			return posts == 2
		}
		return false
	}))
	out := callMap(env, "manage_drive_access", map[string]any{"file_id": "Q1", "action": "grant_batch",
		"recipients": `[{"email":"a@school.org"},{"email":"b@school.org"},{"email":"c@school.org"}]`})
	results := out["results"].([]any)
	var got []string
	for _, r := range results {
		got = append(got, r.(map[string]any)["outcome"].(string))
	}
	if strings.Join(got, ",") != "shared,unknown,shared" || out["succeeded"] != float64(2) || out["unknown"] != float64(1) ||
		!strings.Contains(out["warning"].(string), "may or may not") ||
		!strings.Contains(results[1].(map[string]any)["error"].(string), "may or may not have been applied") ||
		results[2].(map[string]any)["permission"].(map[string]any)["permission_id"] != "p-c@school.org" {
		t.Fatalf("grant_batch %v", out)
	}

	// Nothing confirmed: an error result that still lists every recipient.
	env3, _ := sharingEnv(t, nil, func(*gapitest.Req) any { return gapitest.Error(400, "invalidSharingRequest", "No Google account") }, nil)
	res := env3.Call("manage_drive_access", map[string]any{"file_id": "Q1", "action": "grant_batch",
		"recipients": `[{"email":"x@school.org"},{"email":"y@school.org","role":"owner"}]`})
	if !res.IsError {
		t.Fatalf("all failed but not an error: %s", res.Content[0].Text)
	}
	all := decode(t, res.Content[0].Text)
	if all["succeeded"] != float64(0) || len(all["results"].([]any)) != 2 ||
		all["results"].([]any)[0].(map[string]any)["outcome"] != "failed" || all["results"].([]any)[1].(map[string]any)["outcome"] != "invalid" {
		t.Fatalf("all failed %v", all)
	}
}

func TestSharingOutcomesFollowGapiRules(t *testing.T) {
	googleError := func(code int) func(*gapitest.Req) any {
		return func(*gapitest.Req) any { return gapitest.Error(code, "backendError", "Backend Error") }
	}
	firstStepError := func(out map[string]any) string {
		return out["steps"].([]any)[0].(map[string]any)["error"].(string)
	}

	// Google applied the restrictions but its answer was too large to return
	// (status 0, httpStatus 200): done, so the link change follows.
	env, writes := sharingEnv(t, nil, nil, answerIf(tooLargeWire, func(method, path string) bool { return method == "PATCH" && path == "/files/Q1" }))
	out := callMap(env, "set_drive_file_permissions", map[string]any{"file_id": "Q1", "link_sharing": "reader", "writers_can_share": false})
	if out["updated"] != true || len(*writes) != 2 || (*writes)[1].Method != "POST" {
		t.Fatalf("too large but done: %v / %v", out, *writes)
	}

	// Google answers 408 or 5xx: the outcome is unknown (not a refusal), and the file is not made public.
	for _, code := range []int{408, 500, 503} {
		env, writes = sharingEnv(t, googleError(code), nil, nil)
		out = errJSON(t, env, "set_drive_file_permissions", map[string]any{"file_id": "Q1", "link_sharing": "reader", "writers_can_share": false})
		if got := strings.Join(stepOutcomes(out), ","); got != "unknown,not_sent" || len(*writes) != 1 ||
			!strings.Contains(firstStepError(out), "may or may not") || !strings.Contains(firstStepError(out), fmt.Sprintf("HTTP %d", code)) {
			t.Fatalf("HTTP %d: %v / %v", code, out, *writes)
		}
	}
	// A single change answered with 503 is reported as unknown, not as Google's refusal.
	env, _ = sharingEnv(t, googleError(503), nil, nil)
	out = errJSON(t, env, "set_drive_file_permissions", map[string]any{"file_id": "Q1", "writers_can_share": false})
	if got := strings.Join(stepOutcomes(out), ","); got != "unknown" || !strings.Contains(firstStepError(out), "may or may not") {
		t.Fatalf("single 503: %v", out)
	}

	// grant_batch: 2xx too large to return is shared, 408 and 503 are unknown, 400 is failed.
	posts := 0
	env, _ = sharingEnv(t, nil, func(r *gapitest.Req) any {
		switch r.BodyMap()["emailAddress"] {
		case "b@school.org":
			return gapitest.Error(408, "requestTimeout", "Request Timeout")
		case "c@school.org":
			return gapitest.Error(503, "backendError", "Backend Error")
		case "d@school.org":
			return gapitest.Error(400, "invalidSharingRequest", "No Google account")
		}
		return map[string]any{"id": "pa", "type": "user", "role": "reader", "emailAddress": "a@school.org"}
	}, answerIf(tooLargeWire, func(method, path string) bool {
		if method == "POST" {
			posts++
			return posts == 1
		}
		return false
	}))
	out = callMap(env, "manage_drive_access", map[string]any{"file_id": "Q1", "action": "grant_batch",
		"recipients": `[{"email":"a@school.org"},{"email":"b@school.org"},{"email":"c@school.org"},{"email":"d@school.org"}]`})
	results := out["results"].([]any)
	var got []string
	for _, r := range results {
		got = append(got, r.(map[string]any)["outcome"].(string))
	}
	if strings.Join(got, ",") != "shared,unknown,unknown,failed" || out["succeeded"] != float64(1) || out["unknown"] != float64(2) ||
		results[0].(map[string]any)["ok"] != true || !strings.Contains(results[2].(map[string]any)["error"].(string), "may or may not") ||
		!strings.Contains(results[3].(map[string]any)["error"].(string), "HTTP 400") {
		t.Fatalf("grant_batch %v", out)
	}
}

// hiddenFiles are files whose sharing the user cannot see.
var hiddenFiles = map[string]map[string]any{
	// A file shared with the user as a viewer: Drive leaves out "permissions".
	"H1": {"id": "H1", "name": "Shared poster.png", "mimeType": "image/png", "shared": true, "webViewLink": "https://drive.google.com/file/d/H1/view",
		"capabilities": map[string]any{"canShare": false}},
	// A shared drive item whose permissions.list is refused.
	"SD2": {"id": "SD2", "name": "Drive notes", "mimeType": mDoc, "driveId": "DRV2", "capabilities": map[string]any{"canShare": false}},
}

func TestHiddenPermissionsAreUnknown(t *testing.T) {
	env, _ := newEnv(t)
	serveFiles(env, hiddenFiles, nil)
	env.Fake.On("GET", gapi.Drive, "/files/{id}/permissions", func(r *gapitest.Req) any {
		return gapitest.Error(403, "insufficientFilePermissions", "The user does not have sufficient permissions for this file.")
	})
	env.Fake.On("GET", gapi.Drive, "/files", func(r *gapitest.Req) any {
		return map[string]any{"files": []map[string]any{{"id": "H1", "name": "Shared poster.png", "mimeType": "image/png"}}}
	})
	out := callMap(env, "check_drive_file_public_access", map[string]any{"file_name": "Shared poster.png"})
	if out["public"] != "unknown" || out["link_sharing"] != "unknown" || out["permissions_visible"] != false || out["image_url"] != nil ||
		!strings.Contains(out["hint"].(string), "cannot see") {
		t.Fatalf("check public %v", out)
	}
	if q := env.Fake.Find("GET", gapi.Drive, "/files/H1")[0].Query.Get("fields"); !strings.Contains(q, "capabilities(canShare)") {
		t.Errorf("fields %s", q)
	}
	for _, id := range []string{"H1", "SD2"} {
		out = callMap(env, "get_drive_shareable_link", map[string]any{"file_id": id})
		if out["link_sharing"] != "unknown" || out["permissions"] != nil || out["permissions_visible"] != false || !strings.Contains(out["note"].(string), "unknown") {
			t.Fatalf("%s link %v", id, out)
		}
		sharing := callMap(env, "get_drive_file_permissions", map[string]any{"file_id": id})["sharing"].(map[string]any)
		if sharing["link_sharing"] != "unknown" || sharing["permissions_visible"] != false || sharing["permission_count"] != nil {
			t.Fatalf("%s permissions %v", id, sharing)
		}
	}

	// Changing link sharing is refused before anything is sent ("off" is not "already off").
	env.Fake.Reset()
	if msg := env.CallErr("set_drive_file_permissions", map[string]any{"file_id": "H1", "link_sharing": "off", "writers_can_share": false}); !strings.Contains(msg, "cannot change link sharing") ||
		!strings.Contains(msg, "Nothing was changed") {
		t.Fatal(msg)
	}
	for _, r := range env.Fake.Requests() {
		if r.Method != "GET" {
			t.Fatalf("sent %s", r)
		}
	}
}

func TestResourceKeys(t *testing.T) {
	for in, want := range map[string]string{
		"https://drive.google.com/file/d/F1/view?usp=sharing&resourcekey=0-abc_DEF-9": "0-abc_DEF-9",
		"https://drive.google.com/drive/folders/F1?resourceKey=0-xyz":                 "0-xyz",
		"https://docs.google.com/document/d/D1/edit?resourcekey=0-k#heading=h.1":      "0-k",
		"https://drive.google.com/open?id=F1&resourcekey=bad%20key":                   "",
		"https://example.com/file/d/F1/view?resourcekey=0-abc":                        "",
		"F1": "",
	} {
		if got := resourceKeyFromURL(in); got != want {
			t.Errorf("resourceKeyFromURL(%q) = %q, want %q", in, got, want)
		}
	}

	env, _ := newEnv(t)
	files := map[string]map[string]any{
		"SCK": {"id": "SCK", "name": "Old handout", "mimeType": mShort,
			"shortcutDetails": map[string]any{"targetId": "TGT", "targetMimeType": "application/pdf", "targetResourceKey": "0-target"}},
	}
	serveFiles(env, files, nil)
	env.Fake.On("DELETE", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any { return gapitest.Error(404, "notFound", "File not found: "+r.Param("id")) })

	// A link with a resource key that the account has never opened.
	link := "https://drive.google.com/file/d/KEYED/view?usp=sharing&resourcekey=0-abc_DEF"
	msg := env.CallErr("get_drive_shareable_link", map[string]any{"file_id": link})
	if !strings.Contains(msg, "included its resource key") || !strings.Contains(msg, "resourcekey=0-abc_DEF") || !strings.Contains(msg, link) || !strings.Contains(msg, "open") {
		t.Fatal(msg)
	}
	// A shortcut to such a file: the target's key comes from shortcutDetails.
	msg = env.CallErr("get_drive_file_content", map[string]any{"file_id": "SCK"})
	if !strings.Contains(msg, "https://drive.google.com/open?id=TGT&resourcekey=0-target") {
		t.Fatal(msg)
	}
	if q := env.Fake.Find("GET", gapi.Drive, "/files/SCK")[0].Query.Get("fields"); !strings.Contains(q, "targetResourceKey") {
		t.Errorf("fields %s", q)
	}
	msg = env.CallErr("delete_drive_file", map[string]any{"file_id": link, "permanent": true})
	if !strings.Contains(msg, "resourcekey=0-abc_DEF") {
		t.Fatal(msg)
	}
	// Without a key a 404 stays Google's 404.
	if msg := env.CallErr("get_drive_shareable_link", map[string]any{"file_id": "https://drive.google.com/file/d/KEYED/view"}); !strings.Contains(msg, "HTTP 404") || strings.Contains(msg, "resource key") {
		t.Fatal(msg)
	}
}

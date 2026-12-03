package gapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
)

func TestClientJSONDownloadUploadBatch(t *testing.T) {
	f := gapitest.New(t)
	f.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		if r.Download {
			return gapitest.Bytes([]byte("hello"), "text/plain", "")
		}
		return map[string]any{"id": r.Param("id"), "name": "Notes & <stuff>", "fields": r.Query.Get("fields")}
	})
	f.On("POST", gapi.DriveUpload, "/files", func(r *gapitest.Req) any {
		return map[string]any{"id": "new", "name": r.BodyMap()["name"], "size": len(r.MediaBytes())}
	})
	f.On("DELETE", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any { return nil })
	f.On("GET", gapi.Sheets, "/spreadsheets/{id}/values/{range}", func(r *gapitest.Req) any {
		return map[string]any{"range": r.Param("range")}
	})
	c := gapi.New(f, 1<<20)
	ctx := context.Background()

	var file struct{ ID, Name, Fields string }
	if err := c.Get(ctx, gapi.Drive, gapi.Path("/files/%s", "a/b"), gapi.Q("fields", "id,name", "empty", ""), &file); err != nil {
		t.Fatal(err)
	}
	if file.ID != "a/b" || file.Name != "Notes & <stuff>" || file.Fields != "id,name" {
		t.Fatalf("got %+v", file)
	}
	if last := f.Last(); last.Path != "/files/a%2Fb" || last.Query.Has("empty") {
		t.Fatalf("request %s", last)
	}

	dl, err := c.Download(ctx, gapi.Drive, "/files/x", gapi.Q("alt", "media"))
	if err != nil || string(dl.Data) != "hello" || dl.MimeType != "text/plain" {
		t.Fatalf("download %+v %v", dl, err)
	}

	var created map[string]any
	if err := c.Upload(ctx, "POST", "/files", nil, map[string]any{"name": "a.txt"}, gapi.MediaBytes([]byte("abc"), "text/plain"), &created); err != nil {
		t.Fatal(err)
	}
	if created["id"] != "new" || created["size"].(float64) != 3 {
		t.Fatalf("created %v", created)
	}
	if err := c.Delete(ctx, gapi.Drive, "/files/x", nil); err != nil {
		t.Fatal(err)
	}

	var rng map[string]string
	if err := c.Get(ctx, gapi.Sheets, gapi.Path("/spreadsheets/%s/values/%s", "s1", "My Sheet!A1:B2"), nil, &rng); err != nil {
		t.Fatal(err)
	}
	if rng["range"] != "My Sheet!A1:B2" {
		t.Fatalf("range %v", rng)
	}

	f.Reset()
	f.AllowUnmatched = true
	resps, err := c.Batch(ctx, true,
		&gapi.Request{API: gapi.Drive, Method: "GET", Path: "/files/1"},
		&gapi.Request{API: gapi.Drive, Method: "GET", Path: "/nope"},
	)
	if err != nil || len(resps) != 2 {
		t.Fatalf("batch %v %v", resps, err)
	}
	if resps[0].Err() != nil || resps[1].Err() == nil {
		t.Fatalf("batch errors: %v %v", resps[0].Err(), resps[1].Err())
	}
	if calls := f.Calls(); len(calls) != 1 {
		t.Fatalf("batch used %d round trips", len(calls))
	}
}

func TestErrors(t *testing.T) {
	f := gapitest.New(t)
	f.On("GET", gapi.Docs, "/documents/{id}", func(r *gapitest.Req) any {
		switch r.Param("id") {
		case "missing":
			return gapitest.Error(404, "notFound", "Requested entity was not found.")
		case "disabled":
			return gapitest.Status(403, map[string]any{"error": map[string]any{
				"code": 403, "status": "PERMISSION_DENIED",
				"message": "Google Docs API has not been used in project 123 before or it is disabled.",
				"details": []map[string]any{{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "SERVICE_DISABLED"}},
			}})
		case "scope":
			return gapitest.Error(403, "insufficientPermissions", "Request had insufficient authentication scopes.")
		}
		return gapitest.Error(500, "backendError", "boom")
	})
	c := gapi.New(f, 1<<20)
	ctx := context.Background()

	err := c.Get(ctx, gapi.Docs, "/documents/missing", nil, nil)
	if !gapi.IsNotFound(err) {
		t.Fatalf("want not found, got %v", err)
	}
	var ufe interface{ UserFacing() string }
	for id, want := range map[string]string{
		"missing":  "Google Docs returned HTTP 404 (notFound): Requested entity was not found.",
		"disabled": `add "Google Docs API" under Services`,
		"scope":    "OAuth scope",
		"boom":     "try again in a minute",
	} {
		err := c.Get(ctx, gapi.Docs, "/documents/"+id, nil, nil)
		var ok bool
		ufe, ok = err.(interface{ UserFacing() string })
		if !ok || !strings.Contains(ufe.UserFacing(), want) {
			t.Errorf("%s: %v", id, err)
		}
	}
}

func TestRPCCall(t *testing.T) {
	f := gapitest.New(t)
	f.OnRPC("forms.get", func(params json.RawMessage) (any, error) {
		return map[string]any{"title": "Quiz", "params": string(params)}, nil
	})
	c := gapi.New(f, 1<<20)
	var out map[string]string
	if err := c.Call(context.Background(), "forms.get", map[string]string{"formId": "f1"}, &out); err != nil {
		t.Fatal(err)
	}
	if out["title"] != "Quiz" || out["params"] != `{"formId":"f1"}` {
		t.Fatalf("got %v", out)
	}
	if err := c.Call(context.Background(), "forms.nope", nil, nil); err == nil || !strings.Contains(err.Error(), "forms.nope") {
		t.Fatalf("want unknown method, got %v", err)
	}
}

func TestNotCompletedAndFilePermissionErrors(t *testing.T) {
	f := gapitest.New(t)
	f.On("POST", gapi.Tasks, "/lists/{l}/tasks", func(r *gapitest.Req) any { return gapitest.NotCompleted("timeout") })
	f.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
		return gapitest.Error(403, "insufficientFilePermissions", "The user does not have sufficient permissions for file x.")
	})
	c := gapi.New(f, 1<<20)
	resps, err := c.Batch(context.Background(), false, &gapi.Request{API: gapi.Tasks, Method: "POST", Path: "/lists/L/tasks", Body: map[string]any{}})
	if err != nil || resps[0].Status != 0 {
		t.Fatalf("%v %v", resps, err)
	}
	if e, ok := resps[0].Err().(interface{ UserFacing() string }); !ok || !strings.Contains(e.UserFacing(), "may or may not have been applied") {
		t.Fatalf("not completed: %v", resps[0].Err())
	}
	err = c.Get(context.Background(), gapi.Drive, "/files/x", nil, nil)
	if e, ok := err.(interface{ UserFacing() string }); !ok || strings.Contains(e.UserFacing(), "OAuth scope") || !strings.Contains(e.UserFacing(), "ask its owner") {
		t.Fatalf("file permission error: %v", err)
	}
}

func TestOutcomes(t *testing.T) {
	for _, c := range []struct {
		status, http int
		want         gapi.Outcome
	}{{200, 0, gapi.Done}, {0, 200, gapi.Done}, {404, 0, gapi.Failed}, {0, 403, gapi.Failed}, {0, 0, gapi.Unknown},
		{408, 0, gapi.Unknown}, {503, 0, gapi.Unknown}, {429, 0, gapi.Failed}} {
		if got := gapi.OutcomeOf(c.status, c.http); got != c.want {
			t.Errorf("OutcomeOf(%d, %d) = %v", c.status, c.http, got)
		}
	}
	if gapi.ErrOutcome(errors.New("bridge timeout")) != gapi.Unknown {
		t.Error("transport errors are unknown")
	}
}

func TestWriteServerErrorsAreUncertain(t *testing.T) {
	f := gapitest.New(t)
	f.On("POST", gapi.Tasks, "/lists/{l}/tasks", func(r *gapitest.Req) any { return gapitest.Error(503, "backendError", "boom") })
	f.On("GET", gapi.Tasks, "/lists/{l}/tasks", func(r *gapitest.Req) any { return gapitest.Error(503, "backendError", "boom") })
	c := gapi.New(f, 1<<20)
	err := c.Post(context.Background(), gapi.Tasks, "/lists/L/tasks", nil, map[string]any{}, nil)
	if e, ok := err.(interface{ UserFacing() string }); !ok || !strings.Contains(e.UserFacing(), "may or may not have been applied") {
		t.Fatalf("write 503: %v", err)
	}
	err = c.Get(context.Background(), gapi.Tasks, "/lists/L/tasks", nil, nil)
	if e, ok := err.(interface{ UserFacing() string }); !ok || !strings.Contains(e.UserFacing(), "try again in a minute") {
		t.Fatalf("read 503: %v", err)
	}
}

func TestTooLargeItemIsDone(t *testing.T) {
	f := gapitest.New(t)
	f.On("POST", gapi.Drive, "/files/{id}/permissions", func(r *gapitest.Req) any { return gapitest.TooLarge(200) })
	c := gapi.New(f, 1<<20)
	resps, err := c.Batch(context.Background(), false, &gapi.Request{API: gapi.Drive, Method: "POST", Path: "/files/f/permissions", Body: map[string]any{}})
	if err != nil || resps[0].Outcome() != gapi.Done || resps[0].HTTPStatus != 200 {
		t.Fatalf("%+v %v", resps, err)
	}
	if e, ok := resps[0].Err().(interface{ UserFacing() string }); !ok || !strings.Contains(e.UserFacing(), "too large to return") {
		t.Fatalf("message: %v", resps[0].Err())
	}
}

package tasks

import (
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

func TestListTasksNestsSubtasks(t *testing.T) {
	env := wstest.New(t)
	env.Fake.On("GET", gapi.Tasks, "/lists/{list}/tasks", func(r *gapitest.Req) any {
		if r.Param("list") != "@default" || r.Query.Get("showCompleted") != "true" || r.Query.Get("dueMax") != "2026-10-31T00:00:00.000Z" {
			t.Errorf("request %s", r)
		}
		return map[string]any{"items": []map[string]any{
			{"id": "c", "title": "Sub", "status": "needsAction", "parent": "a", "position": "0001"},
			{"id": "b", "title": "Second", "status": "completed", "position": "0002", "completed": "2026-10-10T00:00:00.000Z"},
			{"id": "a", "title": "First", "status": "needsAction", "position": "0001", "due": "2026-10-20T00:00:00.000Z"},
		}, "nextPageToken": "p2"}
	})
	env.Register(New(env.Deps))
	var out struct {
		Tasks []struct {
			TaskID   string `json:"task_id"`
			Due      string `json:"due"`
			Subtasks []struct {
				TaskID string `json:"task_id"`
				Parent string `json:"parent"`
			} `json:"subtasks"`
		} `json:"tasks"`
		Next string `json:"next_page_token"`
	}
	env.CallJSON("list_tasks", map[string]any{"task_list_id": "@default", "due_max": "2026-10-31"}, &out)
	if len(out.Tasks) != 2 || out.Tasks[0].TaskID != "a" || out.Tasks[1].TaskID != "b" || out.Next != "p2" {
		t.Fatalf("got %+v", out)
	}
	if out.Tasks[0].Due != "2026-10-20" || len(out.Tasks[0].Subtasks) != 1 || out.Tasks[0].Subtasks[0].TaskID != "c" || out.Tasks[0].Subtasks[0].Parent != "" {
		t.Fatalf("nesting %+v", out.Tasks[0])
	}
}

func TestManageTask(t *testing.T) {
	env := wstest.New(t)
	env.Fake.On("POST", gapi.Tasks, "/lists/{list}/tasks", func(r *gapitest.Req) any {
		b := r.BodyMap()
		if b["title"] != "Essay" || b["due"] != "2026-10-20T00:00:00.000Z" || r.Query.Get("parent") != "p1" {
			t.Errorf("create %s %s", r, r.Body)
		}
		return map[string]any{"id": "n1", "title": "Essay", "status": "needsAction", "due": b["due"]}
	})
	env.Fake.On("PATCH", gapi.Tasks, "/lists/{list}/tasks/{id}", func(r *gapitest.Req) any {
		b := r.BodyMap()
		if _, ok := b["completed"]; !ok || b["completed"] != nil || b["status"] != "needsAction" {
			t.Errorf("reopen body %s", r.Body)
		}
		return map[string]any{"id": r.Param("id"), "title": "Essay", "status": "needsAction"}
	})
	env.Fake.On("POST", gapi.Tasks, "/lists/{list}/tasks/{id}/move", func(r *gapitest.Req) any {
		if r.Query.Get("destinationTasklist") != "L2" {
			t.Errorf("move %s", r)
		}
		return map[string]any{"id": r.Param("id"), "title": "Essay", "status": "needsAction"}
	})
	env.Fake.On("DELETE", gapi.Tasks, "/lists/{list}/tasks/{id}", func(r *gapitest.Req) any { return nil })
	env.Register(New(env.Deps))

	env.CallJSON("manage_task", map[string]any{"action": "create", "task_list_id": "L1", "title": "Essay", "due": "2026-10-20T23:30:00-04:00", "parent": "p1"}, nil)
	env.CallJSON("manage_task", map[string]any{"action": "update", "task_list_id": "L1", "task_id": "n1", "status": "needsAction"}, nil)
	env.CallJSON("manage_task", map[string]any{"action": "move", "task_list_id": "L1", "task_id": "n1", "destination_task_list": "L2"}, nil)
	env.CallJSON("manage_task", map[string]any{"action": "delete", "task_list_id": "L1", "task_id": "n1"}, nil)

	if msg := env.CallErr("manage_task", map[string]any{"action": "create", "task_list_id": "L1"}); !strings.Contains(msg, "title is required") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_task", map[string]any{"action": "update", "task_list_id": "L1", "task_id": "x"}); !strings.Contains(msg, "at least one") {
		t.Fatal(msg)
	}
	if msg := env.CallErr("manage_task", map[string]any{"action": "create", "task_list_id": "L1", "title": "x", "due": "next week"}); !strings.Contains(msg, "not a date") {
		t.Fatal(msg)
	}
}

func TestReadOnlyAndTiers(t *testing.T) {
	env := wstest.New(t, wstest.ReadOnly)
	env.Register(New(env.Deps))
	for _, n := range env.ToolNames() {
		if strings.HasPrefix(n, "manage_") {
			t.Fatalf("write tool %s registered in read-only mode", n)
		}
	}
	env = wstest.New(t, wstest.Tier("core"))
	env.Register(New(env.Deps))
	if got := strings.Join(env.ToolNames(), ","); got != "list_tasks,get_task,manage_task" {
		t.Fatalf("core tools: %s", got)
	}
}

func TestGoogleErrorIsShown(t *testing.T) {
	env := wstest.New(t)
	env.Fake.On("GET", gapi.Tasks, "/lists/{list}/tasks/{id}", func(r *gapitest.Req) any {
		return gapitest.Error(404, "notFound", "Task not found.")
	})
	env.Register(New(env.Deps))
	if msg := env.CallErr("get_task", map[string]any{"task_list_id": "L", "task_id": "zz"}); !strings.Contains(msg, "Google Tasks returned HTTP 404") {
		t.Fatal(msg)
	}
}

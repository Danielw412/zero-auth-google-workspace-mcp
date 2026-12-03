// Package tasks is the Google Tasks service module: task lists and tasks
// through the Tasks REST API, called by Apps Script (Workspace.gs).
package tasks

import (
	"context"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/server"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/store"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

const instructions = `Google Tasks (live through Apps Script):
- list_task_lists, then list_tasks with a task_list_id ("@default" is the user's default list). get_task reads one task.
- manage_task creates, updates (title, notes, due date, status completed/needsAction), deletes or moves tasks (subtasks via parent). manage_task_list creates, renames, deletes lists or clears completed tasks. Only change tasks the user asked about.`

// Service implements server.Service for Google Tasks.
type Service struct{ ws.Kit }

func New(d server.Deps) *Service { return &Service{Kit: ws.NewKit(d)} }

func (s *Service) Name() string                                      { return "tasks" }
func (s *Service) RegisterStore(context.Context, *store.Store) error { return nil }
func (s *Service) RegisterRoutes(server.RouteRegistrar)              {}
func (s *Service) RegisterActions(server.ActionRegistrar)            {}

func (s *Service) RegisterMCP(reg *mcp.Registry) {
	s.Register(reg, s.tools())
	reg.AddInstructions(instructions)
}

func (s *Service) tools() []ws.Tool {
	return []ws.Tool{
		{
			Name: "list_task_lists", Title: "List task lists", Tier: ws.Complete, Kind: ws.Read,
			Description: "List the user's Google Tasks lists (id, title, updated).",
			Schema: `{"type":"object","properties":{
				"max_results":{"type":"integer","minimum":1,"maximum":1000,"description":"Default 100"},
				"page_token":{"type":"string"}},"additionalProperties":false}`,
			Run: ws.Handler(s.listTaskLists),
		},
		{
			Name: "get_task_list", Title: "Get a task list", Tier: ws.Complete, Kind: ws.Read,
			Description: "Get one Google Tasks list by ID.",
			Schema:      `{"type":"object","properties":{"task_list_id":{"type":"string"}},"required":["task_list_id"],"additionalProperties":false}`,
			Run:         ws.Handler(s.getTaskList),
		},
		{
			Name: "manage_task_list", Title: "Manage a task list", Tier: ws.Complete, Kind: ws.Destructive,
			Description: "Create, rename (update), delete a Google Tasks list, or clear_completed (hide all completed tasks in it).",
			Schema: `{"type":"object","properties":{
				"action":{"type":"string","enum":["create","update","delete","clear_completed"]},
				"task_list_id":{"type":"string","description":"Required except for create"},
				"title":{"type":"string","description":"For create and update"}},
				"required":["action"],"additionalProperties":false}`,
			Run: ws.Handler(s.manageTaskList),
		},
		{
			Name: "list_tasks", Title: "List tasks", Tier: ws.Core, Kind: ws.Read,
			Description: "List tasks in a Google Tasks list in display order, with subtasks nested under their parent. " +
				"Filter by completion, due date or update time. Dates are RFC 3339 (2026-10-01T00:00:00Z) or YYYY-MM-DD.",
			Schema: `{"type":"object","properties":{
				"task_list_id":{"type":"string","description":"List ID from list_task_lists, or @default"},
				"max_results":{"type":"integer","minimum":1,"maximum":100,"description":"Default 100"},
				"page_token":{"type":"string"},
				"show_completed":{"type":"boolean","description":"Default true"},
				"show_deleted":{"type":"boolean"},
				"show_hidden":{"type":"boolean","description":"Include completed tasks hidden by clear_completed"},
				"show_assigned":{"type":"boolean","description":"Include tasks assigned from Docs or Chat spaces"},
				"completed_min":{"type":"string"},"completed_max":{"type":"string"},
				"due_min":{"type":"string"},"due_max":{"type":"string"},
				"updated_min":{"type":"string"}},
				"required":["task_list_id"],"additionalProperties":false}`,
			Run: ws.Handler(s.listTasks),
		},
		{
			Name: "get_task", Title: "Get a task", Tier: ws.Core, Kind: ws.Read,
			Description: "Get one task with its notes, due date, status, parent and links.",
			Schema: `{"type":"object","properties":{"task_list_id":{"type":"string"},"task_id":{"type":"string"}},
				"required":["task_list_id","task_id"],"additionalProperties":false}`,
			Run: ws.Handler(s.getTask),
		},
		{
			Name: "manage_task", Title: "Manage a task", Tier: ws.Core, Kind: ws.Destructive,
			Description: "Create, update, delete or move a Google Task. create needs title; update changes only the given fields " +
				"(status \"completed\" marks it done, \"needsAction\" reopens it); move reorders it (previous = sibling to put it after), " +
				"nests it (parent) or moves it to destination_task_list. due is a date (YYYY-MM-DD); Google Tasks keeps no time of day.",
			Schema: `{"type":"object","properties":{
				"action":{"type":"string","enum":["create","update","delete","move"]},
				"task_list_id":{"type":"string"},
				"task_id":{"type":"string","description":"Required except for create"},
				"title":{"type":"string"},
				"notes":{"type":"string"},
				"status":{"type":"string","enum":["needsAction","completed"]},
				"due":{"type":"string","description":"YYYY-MM-DD or RFC 3339; empty string clears it on update"},
				"parent":{"type":"string","description":"Parent task ID (create a subtask or move under it)"},
				"previous":{"type":"string","description":"Sibling task ID to place it after"},
				"destination_task_list":{"type":"string","description":"With move: another list ID"}},
				"required":["action","task_list_id"],"additionalProperties":false}`,
			Run: ws.Handler(s.manageTask),
		},
	}
}

// ---------------------------------------------------------------------------

type taskList struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Updated string `json:"updated,omitempty"`
}

type task struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Notes     string `json:"notes,omitempty"`
	Status    string `json:"status"`
	Due       string `json:"due,omitempty"`
	Completed string `json:"completed,omitempty"`
	Updated   string `json:"updated,omitempty"`
	Parent    string `json:"parent,omitempty"`
	Position  string `json:"position,omitempty"`
	Deleted   bool   `json:"deleted,omitempty"`
	Hidden    bool   `json:"hidden,omitempty"`
	WebLink   string `json:"webViewLink,omitempty"`
	Links     []struct {
		Type        string `json:"type"`
		Description string `json:"description"`
		Link        string `json:"link"`
	} `json:"links,omitempty"`
	AssignmentInfo map[string]any `json:"assignmentInfo,omitempty"`
}

func (t task) summary() map[string]any {
	m := map[string]any{"task_id": t.ID, "title": t.Title, "status": t.Status}
	if t.Notes != "" {
		m["notes"] = t.Notes
	}
	if t.Due != "" {
		m["due"] = strings.TrimSuffix(t.Due, "T00:00:00.000Z")
	}
	if t.Completed != "" {
		m["completed"] = t.Completed
	}
	if t.Updated != "" {
		m["updated"] = t.Updated
	}
	if t.Parent != "" {
		m["parent"] = t.Parent
	}
	if t.Deleted {
		m["deleted"] = true
	}
	if t.Hidden {
		m["hidden"] = true
	}
	if t.WebLink != "" {
		m["url"] = t.WebLink
	}
	if len(t.Links) > 0 {
		m["links"] = t.Links
	}
	if t.AssignmentInfo != nil {
		m["assignment"] = t.AssignmentInfo
	}
	return m
}

func listPath(id string) string { return gapi.Path("/users/@me/lists/%s", id) }

func tasksPath(listID string) string { return gapi.Path("/lists/%s/tasks", listID) }

func taskPath(listID, taskID string) string { return gapi.Path("/lists/%s/tasks/%s", listID, taskID) }

func checkListID(id string) error { return ws.CheckID("task_list_id", id) }

// ---------------------------------------------------------------------------

type listListsArgs struct {
	MaxResults int    `json:"max_results"`
	PageToken  string `json:"page_token"`
}

func (s *Service) listTaskLists(ctx context.Context, a listListsArgs) (any, error) {
	var out struct {
		Items         []taskList `json:"items"`
		NextPageToken string     `json:"nextPageToken"`
	}
	q := gapi.Q("maxResults", strconv.Itoa(ws.Clamp(a.MaxResults, 100, 1, 1000)), "pageToken", a.PageToken)
	if err := s.API.Get(ctx, gapi.Tasks, "/users/@me/lists", q, &out); err != nil {
		return nil, err
	}
	lists := make([]map[string]any, 0, len(out.Items))
	for _, l := range out.Items {
		lists = append(lists, map[string]any{"task_list_id": l.ID, "title": l.Title, "updated": l.Updated})
	}
	res := map[string]any{"task_lists": lists}
	if out.NextPageToken != "" {
		res["next_page_token"] = out.NextPageToken
	}
	return res, nil
}

type listIDArgs struct {
	TaskListID string `json:"task_list_id"`
}

func (s *Service) getTaskList(ctx context.Context, a listIDArgs) (any, error) {
	if err := checkListID(a.TaskListID); err != nil {
		return nil, err
	}
	var l taskList
	if err := s.API.Get(ctx, gapi.Tasks, listPath(a.TaskListID), nil, &l); err != nil {
		return nil, err
	}
	return map[string]any{"task_list_id": l.ID, "title": l.Title, "updated": l.Updated}, nil
}

type manageListArgs struct {
	Action     string `json:"action"`
	TaskListID string `json:"task_list_id"`
	Title      string `json:"title"`
}

func (s *Service) manageTaskList(ctx context.Context, a manageListArgs) (any, error) {
	if a.Action != "create" {
		if err := checkListID(a.TaskListID); err != nil {
			return nil, err
		}
	}
	switch a.Action {
	case "create":
		if err := ws.Need("title", a.Title); err != nil {
			return nil, err
		}
		var l taskList
		if err := s.API.Post(ctx, gapi.Tasks, "/users/@me/lists", nil, map[string]any{"title": a.Title}, &l); err != nil {
			return nil, err
		}
		return map[string]any{"created": true, "task_list_id": l.ID, "title": l.Title}, nil
	case "update":
		if err := ws.Need("title", a.Title); err != nil {
			return nil, err
		}
		var l taskList
		if err := s.API.Patch(ctx, gapi.Tasks, listPath(a.TaskListID), nil, map[string]any{"title": a.Title}, &l); err != nil {
			return nil, err
		}
		return map[string]any{"updated": true, "task_list_id": l.ID, "title": l.Title}, nil
	case "delete":
		if err := s.API.Delete(ctx, gapi.Tasks, listPath(a.TaskListID), nil); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "task_list_id": a.TaskListID}, nil
	case "clear_completed":
		if err := s.API.Post(ctx, gapi.Tasks, gapi.Path("/lists/%s/clear", a.TaskListID), nil, nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"cleared": true, "task_list_id": a.TaskListID}, nil
	}
	return nil, ws.OneOf("action", a.Action, "create", "update", "delete", "clear_completed")
}

type listTasksArgs struct {
	TaskListID    string `json:"task_list_id"`
	MaxResults    int    `json:"max_results"`
	PageToken     string `json:"page_token"`
	ShowCompleted *bool  `json:"show_completed"`
	ShowDeleted   bool   `json:"show_deleted"`
	ShowHidden    bool   `json:"show_hidden"`
	ShowAssigned  bool   `json:"show_assigned"`
	CompletedMin  string `json:"completed_min"`
	CompletedMax  string `json:"completed_max"`
	DueMin        string `json:"due_min"`
	DueMax        string `json:"due_max"`
	UpdatedMin    string `json:"updated_min"`
}

func (s *Service) listTasks(ctx context.Context, a listTasksArgs) (any, error) {
	if err := checkListID(a.TaskListID); err != nil {
		return nil, err
	}
	q := gapi.Q("maxResults", strconv.Itoa(ws.Clamp(a.MaxResults, 100, 1, 100)), "pageToken", a.PageToken)
	for name, v := range map[string]string{
		"completedMin": a.CompletedMin, "completedMax": a.CompletedMax, "dueMin": a.DueMin, "dueMax": a.DueMax, "updatedMin": a.UpdatedMin,
	} {
		if v == "" {
			continue
		}
		ts, err := timestamp(v)
		if err != nil {
			return nil, mcp.UserErr("%s: %v", name, err)
		}
		q.Set(name, ts)
	}
	showCompleted := a.ShowCompleted == nil || *a.ShowCompleted
	q.Set("showCompleted", strconv.FormatBool(showCompleted))
	if a.ShowDeleted {
		q.Set("showDeleted", "true")
	}
	if a.ShowHidden || (showCompleted && (a.CompletedMin != "" || a.CompletedMax != "")) {
		q.Set("showHidden", "true")
	}
	if a.ShowAssigned {
		q.Set("showAssigned", "true")
	}
	var out struct {
		Items         []task `json:"items"`
		NextPageToken string `json:"nextPageToken"`
	}
	if err := s.API.Get(ctx, gapi.Tasks, tasksPath(a.TaskListID), q, &out); err != nil {
		return nil, err
	}
	res := map[string]any{"task_list_id": a.TaskListID, "tasks": nest(out.Items), "count": len(out.Items)}
	if out.NextPageToken != "" {
		res["next_page_token"] = out.NextPageToken
	}
	return res, nil
}

// nest orders tasks by position and puts subtasks under their parent (a
// parent missing from this page leaves its subtasks at the top level).
func nest(items []task) []map[string]any {
	sort.SliceStable(items, func(i, j int) bool { return items[i].Position < items[j].Position })
	byID := map[string]map[string]any{}
	for _, t := range items {
		byID[t.ID] = t.summary()
	}
	var top []map[string]any
	for _, t := range items {
		m := byID[t.ID]
		if p, ok := byID[t.Parent]; ok && t.Parent != "" {
			subs, _ := p["subtasks"].([]map[string]any)
			p["subtasks"] = append(subs, m)
			delete(m, "parent")
			continue
		}
		top = append(top, m)
	}
	if top == nil {
		top = []map[string]any{}
	}
	return top
}

type taskIDArgs struct {
	TaskListID string `json:"task_list_id"`
	TaskID     string `json:"task_id"`
}

func (s *Service) getTask(ctx context.Context, a taskIDArgs) (any, error) {
	if err := checkListID(a.TaskListID); err != nil {
		return nil, err
	}
	if err := ws.CheckID("task_id", a.TaskID); err != nil {
		return nil, err
	}
	var t task
	if err := s.API.Get(ctx, gapi.Tasks, taskPath(a.TaskListID, a.TaskID), nil, &t); err != nil {
		return nil, err
	}
	return t.summary(), nil
}

type manageTaskArgs struct {
	Action              string  `json:"action"`
	TaskListID          string  `json:"task_list_id"`
	TaskID              string  `json:"task_id"`
	Title               *string `json:"title"`
	Notes               *string `json:"notes"`
	Status              string  `json:"status"`
	Due                 *string `json:"due"`
	Parent              string  `json:"parent"`
	Previous            string  `json:"previous"`
	DestinationTaskList string  `json:"destination_task_list"`
}

func (s *Service) manageTask(ctx context.Context, a manageTaskArgs) (any, error) {
	if err := checkListID(a.TaskListID); err != nil {
		return nil, err
	}
	if a.Action != "create" {
		if err := ws.CheckID("task_id", a.TaskID); err != nil {
			return nil, err
		}
	}
	if a.Status != "" {
		if err := ws.OneOf("status", a.Status, "needsAction", "completed"); err != nil {
			return nil, err
		}
	}
	body := map[string]any{}
	if a.Title != nil {
		body["title"] = *a.Title
	}
	if a.Notes != nil {
		body["notes"] = *a.Notes
	}
	if a.Status != "" {
		body["status"] = a.Status
		if a.Status == "needsAction" {
			body["completed"] = nil
		}
	}
	if a.Due != nil {
		if *a.Due == "" {
			body["due"] = nil
		} else {
			ts, err := dueDate(*a.Due)
			if err != nil {
				return nil, mcp.UserErr("due: %v", err)
			}
			body["due"] = ts
		}
	}
	switch a.Action {
	case "create":
		if a.Title == nil || strings.TrimSpace(*a.Title) == "" {
			return nil, mcp.UserErr("title is required to create a task")
		}
		var t task
		if err := s.API.Post(ctx, gapi.Tasks, tasksPath(a.TaskListID), gapi.Q("parent", a.Parent, "previous", a.Previous), body, &t); err != nil {
			return nil, err
		}
		return map[string]any{"created": true, "task": t.summary()}, nil
	case "update":
		if len(body) == 0 {
			return nil, mcp.UserErr("give at least one of title, notes, status or due to update")
		}
		var t task
		if err := s.API.Patch(ctx, gapi.Tasks, taskPath(a.TaskListID, a.TaskID), nil, body, &t); err != nil {
			return nil, err
		}
		return map[string]any{"updated": true, "task": t.summary()}, nil
	case "delete":
		if err := s.API.Delete(ctx, gapi.Tasks, taskPath(a.TaskListID, a.TaskID), nil); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "task_id": a.TaskID}, nil
	case "move":
		if len(body) > 0 {
			return nil, mcp.UserErr("move only moves the task: change title, notes, status or due with a separate update (in the destination list after a move)")
		}
		q := url.Values{}
		for k, v := range map[string]string{"parent": a.Parent, "previous": a.Previous, "destinationTasklist": a.DestinationTaskList} {
			if v != "" {
				q.Set(k, v)
			}
		}
		var t task
		if err := s.API.Post(ctx, gapi.Tasks, taskPath(a.TaskListID, a.TaskID)+"/move", q, nil, &t); err != nil {
			return nil, err
		}
		list := a.TaskListID
		if a.DestinationTaskList != "" {
			list = a.DestinationTaskList
		}
		return map[string]any{"moved": true, "task_list_id": list, "task": t.summary()}, nil
	}
	return nil, ws.OneOf("action", a.Action, "create", "update", "delete", "move")
}

// timestamp accepts YYYY-MM-DD or RFC 3339 and returns RFC 3339 UTC.
func timestamp(v string) (string, error) {
	v = strings.TrimSpace(v)
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t.Format("2006-01-02") + "T00:00:00.000Z", nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return "", mcp.UserErr("%q is not a date (YYYY-MM-DD) or RFC 3339 time", v)
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z"), nil
}

// dueDate keeps only the calendar date (in the given time's own offset):
// Google Tasks stores due dates without a time of day.
func dueDate(v string) (string, error) {
	v = strings.TrimSpace(v)
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t.Format("2006-01-02") + "T00:00:00.000Z", nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return "", mcp.UserErr("%q is not a date (YYYY-MM-DD) or RFC 3339 time", v)
	}
	return t.Format("2006-01-02") + "T00:00:00.000Z", nil
}

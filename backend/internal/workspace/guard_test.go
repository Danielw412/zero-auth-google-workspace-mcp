package workspace_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/server"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/store"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace/wstest"
)

type svc struct{ ws.Kit }

func (s *svc) Name() string                                      { return "t" }
func (s *svc) RegisterStore(context.Context, *store.Store) error { return nil }
func (s *svc) RegisterRoutes(server.RouteRegistrar)              {}
func (s *svc) RegisterActions(server.ActionRegistrar)            {}
func (s *svc) RegisterMCP(reg *mcp.Registry) {
	type args struct {
		Row int `json:"row"`
	}
	s.Register(reg, []ws.Tool{
		{Name: "move_rows", Kind: ws.Destructive, Schema: `{"type":"object"}`, Run: ws.Handler(func(ctx context.Context, a args) (any, error) {
			if err := s.API.Get(ctx, gapi.Sheets, "/s", nil, nil); err != nil { // read first
				return nil, err
			}
			return map[string]any{"ok": true}, s.API.Post(ctx, gapi.Sheets, "/s:move", nil, map[string]any{"row": a.Row}, nil)
		})},
		{Name: "append", Kind: ws.Write, Schema: `{"type":"object"}`, Run: ws.Handler(func(ctx context.Context, a args) (any, error) {
			return map[string]any{"ok": true}, s.API.Post(ctx, gapi.Sheets, "/s:append", nil, map[string]any{"row": a.Row}, nil)
		})},
	})
}

func TestUncertainMultiCallWriteIsNotRepeatedBlindly(t *testing.T) {
	env := wstest.New(t)
	moves, appends := 0, 0
	env.Fake.On("GET", gapi.Sheets, "/s", func(r *gapitest.Req) any { return map[string]any{} })
	env.Fake.On("POST", gapi.Sheets, "/s:move", func(r *gapitest.Req) any {
		moves++
		if moves == 1 {
			return gapitest.Error(503, "backendError", "deadline exceeded") // outcome unknown
		}
		return map[string]any{}
	})
	env.Fake.On("POST", gapi.Sheets, "/s:append", func(r *gapitest.Req) any {
		appends++
		return gapitest.Error(503, "backendError", "deadline exceeded")
	})
	env.Register(&svc{Kit: ws.NewKit(env.Deps)})

	env.CallErr("move_rows", map[string]any{"row": 2})
	if msg := env.CallErr("move_rows", map[string]any{"row": 2}); !strings.Contains(msg, "not repeated") || moves != 1 {
		t.Fatalf("identical retry: %s (moves %d)", msg, moves)
	}
	env.CallJSON("move_rows", map[string]any{"row": 2}, nil) // deliberate repeat runs
	if moves != 2 {
		t.Fatalf("moves %d", moves)
	}
	// Single-call writes are left to the relay's own deduplication.
	env.CallErr("append", map[string]any{"row": 1})
	if msg := env.CallErr("append", map[string]any{"row": 1}); strings.Contains(msg, "not repeated") || appends != 2 {
		t.Fatalf("single-call write was guarded: %s", msg)
	}
}

func TestUnknownArgumentsAreRefused(t *testing.T) {
	env := wstest.New(t)
	env.Register(&strictSvc{Kit: ws.NewKit(env.Deps)})
	if msg := env.CallErr("strict", map[string]any{"titel": "x"}); !strings.Contains(msg, "does not take titel (its arguments: title)") {
		t.Fatal(msg)
	}
	env.CallJSON("strict", map[string]any{"title": "x"}, nil)
}

type strictSvc struct{ ws.Kit }

func (s *strictSvc) Name() string                                      { return "strict" }
func (s *strictSvc) RegisterStore(context.Context, *store.Store) error { return nil }
func (s *strictSvc) RegisterRoutes(server.RouteRegistrar)              {}
func (s *strictSvc) RegisterActions(server.ActionRegistrar)            {}
func (s *strictSvc) RegisterMCP(reg *mcp.Registry) {
	s.Register(reg, []ws.Tool{{Name: "strict", Kind: ws.Read,
		Schema: `{"type":"object","properties":{"title":{"type":"string"}},"additionalProperties":false}`,
		Run:    func(context.Context, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }}})
}

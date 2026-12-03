// Package wstest runs a Workspace service module's MCP tools against a fake
// Apps Script bridge (gapitest), for unit tests:
//
//	env := wstest.New(t)
//	env.Fake.On("GET", gapi.Drive, "/files/{id}", ...)
//	env.Register(drive.New(env.Deps))
//	var out map[string]any
//	env.CallJSON("get_drive_file", map[string]any{"file_id": "f1"}, &out)
package wstest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/config"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/convert"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi/gapitest"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/server"
)

// Env is a test environment for one service module.
type Env struct {
	T    testing.TB
	Fake *gapitest.Fake
	Deps server.Deps
	Reg  *mcp.Registry
}

// Option adjusts the configuration before the service is built.
type Option func(*config.Config)

// ReadOnly sets MCP_ALLOW_WRITE=false.
func ReadOnly(c *config.Config) { c.MCPAllowSend = false }

// Tier sets TOOL_TIER.
func Tier(t string) Option { return func(c *config.Config) { c.ToolTier = t } }

// Now is the fixed time services see (2026-10-14 15:04:05 UTC).
var Now = time.Date(2026, 10, 14, 15, 4, 5, 0, time.UTC)

// New returns an environment with a fresh fake bridge.
func New(t testing.TB, opts ...Option) *Env {
	cfg := config.Config{
		MCPAllowSend:             true,
		ToolTier:                 "complete",
		MCPSendDelay:             time.Minute,
		AttachmentMaxBytes:       10 << 20,
		AttachmentFetchTimeout:   10 * time.Second,
		AttachmentConvertTimeout: 10 * time.Second,
	}
	for _, o := range opts {
		o(&cfg)
	}
	f := gapitest.New(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	conv := convert.New(log)
	conv.Disabled = true
	return &Env{
		T:    t,
		Fake: f,
		Reg:  mcp.NewRegistry(),
		Deps: server.Deps{
			Cfg: cfg, Log: log, Now: func() time.Time { return Now }, Version: "test",
			RPC: f, Converter: conv, AttachSem: make(chan struct{}, 2),
		},
	}
}

// Register adds a service's tools to the registry.
func (e *Env) Register(svc server.Service) {
	svc.RegisterMCP(e.Reg)
}

// ToolNames lists the registered tools.
func (e *Env) ToolNames() []string {
	var out []string
	for _, t := range e.Reg.Tools() {
		out = append(out, t.Name)
	}
	return out
}

// Tool returns a registered tool or fails the test.
func (e *Env) Tool(name string) *mcp.Tool {
	e.T.Helper()
	t := e.Reg.FindTool(name)
	if t == nil {
		e.T.Fatalf("tool %s is not registered (have %v)", name, e.ToolNames())
	}
	return t
}

// Call runs a tool the way the MCP endpoint does and returns its result.
// Errors become IsError results with the message the model would see.
func (e *Env) Call(name string, args any) mcp.ToolResult {
	e.T.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		e.T.Fatal(err)
	}
	if args == nil {
		raw = []byte("{}")
	}
	out, err := e.Tool(name).Run(context.Background(), raw)
	if err != nil {
		var ufe mcp.UserFacingError
		msg := "internal error: " + err.Error()
		if errors.As(err, &ufe) {
			msg = ufe.UserFacing()
		}
		return mcp.ToolResult{Content: []mcp.ToolContent{{Type: "text", Text: msg}}, IsError: true}
	}
	if res, ok := out.(mcp.ToolResult); ok {
		return res
	}
	text, err := mcp.JSONText(out)
	if err != nil {
		e.T.Fatal(err)
	}
	return mcp.ToolResult{Content: []mcp.ToolContent{{Type: "text", Text: text}}}
}

// CallJSON runs a tool that must succeed and decodes its first content block.
func (e *Env) CallJSON(name string, args any, out any) mcp.ToolResult {
	e.T.Helper()
	res := e.Call(name, args)
	if res.IsError {
		e.T.Fatalf("%s failed: %s", name, res.Content[0].Text)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(res.Content[0].Text), out); err != nil {
			e.T.Fatalf("%s: decode %q: %v", name, res.Content[0].Text, err)
		}
	}
	return res
}

// CallErr runs a tool that must fail and returns the error text.
func (e *Env) CallErr(name string, args any) string {
	e.T.Helper()
	res := e.Call(name, args)
	if !res.IsError {
		e.T.Fatalf("%s: want an error, got %s", name, res.Content[0].Text)
	}
	if strings.HasPrefix(res.Content[0].Text, "internal error") {
		e.T.Fatalf("%s: error is not user-facing: %s", name, res.Content[0].Text)
	}
	return res.Content[0].Text
}

// Text joins all text blocks of a result.
func Text(res mcp.ToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

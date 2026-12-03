package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/config"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/store"
)

const (
	testSync = "sync-secret-0123456789abcdef0123456789abcdef"
	testAPI  = "api-secret-0123456789abcdef0123456789abcdef"
)

type fakeDriveService struct{}

func (fakeDriveService) Name() string { return "drive" }

func (fakeDriveService) RegisterStore(ctx context.Context, st *store.Store) error {
	return st.MigrateService(ctx, "drive", []string{
		`CREATE TABLE drive_test (id TEXT PRIMARY KEY, name TEXT NOT NULL);`,
	})
}

func (fakeDriveService) RegisterRoutes(r RouteRegistrar) {
	r.HandleClient("GET /v1/drive/ping", 0, func(w http.ResponseWriter, req *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"service": "drive"})
	})
}

type fakeDriveAction struct{}

func (fakeDriveAction) Parse(raw json.RawMessage) (ParsedAction, error) {
	var in struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := DecodeJSON(bytes.NewReader(raw), &in); err != nil {
		return ParsedAction{}, err
	}
	payload, _ := json.Marshal(map[string]string{"name": in.Name})
	return ParsedAction{Service: "drive", Type: in.Type, Payload: payload}, nil
}

func (fakeDriveAction) ValidateResult(raw json.RawMessage) error { return nil }

func (fakeDriveService) RegisterActions(r ActionRegistrar) {
	r.RegisterAction("drive.create_folder", fakeDriveAction{})
}

func (fakeDriveService) RegisterMCP(reg *mcp.Registry) {
	reg.AddTools(&mcp.Tool{
		Name:        "drive_list_files",
		Description: "List files in Google Drive",
		InputSchema: mcp.MustSchema(`{"type":"object","properties":{},"additionalProperties":false}`),
		Annotations: mcp.ToolAnnotations{ReadOnlyHint: true},
		Run: func(ctx context.Context, args json.RawMessage) (any, error) {
			return map[string]any{"files": []string{"syllabus.pdf"}}, nil
		},
	})
	reg.AddInstructions("Drive: use drive_list_files to browse Google Drive.")
}

func TestMultiServiceRegistrationAndRPCRelay(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Config{
		ListenAddr: "127.0.0.1:0", SyncSecret: testSync, APISecret: testAPI,
		ActionLease: time.Minute, ActionMaxAttempts: 3,
		MCPListenAddr: "127.0.0.1:0", MCPServerName: "gws-mcp",
		AttachmentMaxBytes: 1 << 20, AttachmentFetchTimeout: 5 * time.Second, AttachmentConvertTimeout: 5 * time.Second,
	}
	srv := New(cfg, st, config.NewLoggerTo(io.Discard, slog.LevelError), time.Now, "vtest")
	if err := srv.Register(context.Background(), fakeDriveService{}); err != nil {
		t.Fatal(err)
	}

	apiTS := httptest.NewServer(srv.Routes())
	defer apiTS.Close()
	mcpTS := httptest.NewServer(srv.MCPRoutes())
	defer mcpTS.Close()

	// 1. /v1/sync/ping reports enabled services.
	req, _ := http.NewRequest("GET", apiTS.URL+"/v1/sync/ping", nil)
	req.Header.Set("Authorization", "Bearer "+testSync)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var ping map[string]any
	_ = json.NewDecoder(res.Body).Decode(&ping)
	res.Body.Close()
	svcs, _ := ping["services"].([]any)
	if len(svcs) != 1 || svcs[0] != "drive" {
		t.Fatalf("ping services: %v", ping)
	}

	// 2. Service-registered local route works with API_SECRET.
	req, _ = http.NewRequest("GET", apiTS.URL+"/v1/drive/ping", nil)
	req.Header.Set("Authorization", "Bearer "+testAPI)
	res, err = http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("drive route: %v", err)
	}
	res.Body.Close()

	// 3. Service-registered action queues and completes.
	req, _ = http.NewRequest("POST", apiTS.URL+"/v1/actions", bytes.NewBufferString(`{"type":"drive.create_folder","name":"Chemistry"}`))
	req.Header.Set("Authorization", "Bearer "+testAPI)
	req.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 201 {
		t.Fatalf("create drive action: status=%d err=%v", res.StatusCode, err)
	}
	res.Body.Close()

	// 4. Generic RPC relay rides on /v1/actions/poll and completes via /v1/rpc/relay/{id}.
	rpcDone := make(chan string, 1)
	go func() {
		r, err := srv.Deps().RPC.Call(context.Background(), "docs.get", map[string]string{"id": "d1"}, 1<<20)
		if err != nil {
			rpcDone <- "ERR:" + err.Error()
			return
		}
		rpcDone <- string(r.Result)
	}()

	var rpcID string
	for i := 0; i < 40 && rpcID == ""; i++ {
		req, _ = http.NewRequest("POST", apiTS.URL+"/v1/actions/poll", bytes.NewBufferString(`{"limit":5}`))
		req.Header.Set("Authorization", "Bearer "+testSync)
		req.Header.Set("Content-Type", "application/json")
		res, _ = http.DefaultClient.Do(req)
		var pollResp map[string]any
		_ = json.NewDecoder(res.Body).Decode(&pollResp)
		res.Body.Close()
		if list, ok := pollResp["rpcRequests"].([]any); ok && len(list) > 0 {
			rpcID = list[0].(map[string]any)["id"].(string)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rpcID == "" {
		t.Fatal("rpcRequest was not offered on poll")
	}
	req, _ = http.NewRequest("POST", apiTS.URL+"/v1/rpc/relay/"+rpcID, bytes.NewBufferString(`{"ok":true,"result":{"title":"Notes"}}`))
	req.Header.Set("Authorization", "Bearer "+testSync)
	req.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("rpc relay upload: %v", err)
	}
	res.Body.Close()
	if got := <-rpcDone; got != `{"title":"Notes"}` {
		t.Fatalf("rpc relay result: %s", got)
	}

	// 5. MCP exposes the registered tool and combined instructions.
	req, _ = http.NewRequest("POST", mcpTS.URL+"/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"drive_list_files","arguments":{}}}`))
	req.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("mcp call: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !bytes.Contains(body, []byte("syllabus.pdf")) {
		t.Fatalf("mcp tool result: %s", body)
	}
}

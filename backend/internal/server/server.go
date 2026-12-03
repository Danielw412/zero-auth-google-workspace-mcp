// Package server implements the core HTTP and MCP host that Google Workspace
// service modules (gmail, drive, docs, slides, ...) register into.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/bridge"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/config"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/convert"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/store"
)

type role int

const (
	roleSync   role = iota + 1 // Apps Script: SYNC_SECRET
	roleClient                 // local tools: API_SECRET
)

// Request body limits. Every handler reads through http.MaxBytesReader.
const (
	MaxIngestBody        = 10 << 20
	MaxActionRequestBody = 4 << 20
	MaxListBody          = 1 << 20
	MaxSmallBody         = 64 << 10
	maxConcurrent        = 16
)

// ParsedAction is the validated, normalized output of an ActionHandler.Parse call.
type ParsedAction struct {
	Service        string
	Type           string
	Payload        json.RawMessage
	IdempotencyKey string
	NotBefore      int64
}

// ActionHandler validates outbound action creation and completion payloads for
// one or more action types registered by a Workspace service.
type ActionHandler interface {
	Parse(raw json.RawMessage) (ParsedAction, error)
	ValidateResult(raw json.RawMessage) error
}

// RouteRegistrar lets a Service mount authenticated sync and local-client routes.
type RouteRegistrar interface {
	HandleSync(pattern string, maxBody int64, h http.HandlerFunc)
	HandleClient(pattern string, maxBody int64, h http.HandlerFunc)
	StoreError(w http.ResponseWriter, r *http.Request, err error)
}

// ActionRegistrar lets a Service register outbound action types handled by Apps Script.
type ActionRegistrar interface {
	RegisterAction(actionType string, h ActionHandler)
}

// Service is one Google Workspace integration (e.g. gmail, drive, docs, slides).
type Service interface {
	Name() string
	RegisterStore(ctx context.Context, st *store.Store) error
	RegisterRoutes(r RouteRegistrar)
	RegisterActions(r ActionRegistrar)
	RegisterMCP(r *mcp.Registry)
}

// Deps bundles shared core dependencies handed to Workspace service constructors.
type Deps struct {
	Cfg               config.Config
	Store             *store.Store
	Log               *slog.Logger
	Now               func() time.Time
	Version           string
	AttachmentFetcher bridge.AttachmentFetcher
	AttachmentRelay   *bridge.AttachmentRelay
	RPC               bridge.RPCClient
	RPCRelay          *bridge.RPCRelay
	Converter         *convert.Converter
	AttachSem         chan struct{}
}

// Server owns the HTTP API, MCP endpoint, bridge transport, and registered services.
type Server struct {
	cfg      config.Config
	store    *store.Store
	log      *slog.Logger
	now      func() time.Time
	version  string
	syncHash [32]byte
	apiHash  [32]byte
	sem      chan struct{}

	authLogMu   sync.Mutex
	authLogLast time.Time
	authLogSkip int

	fetcher   bridge.AttachmentFetcher
	attRelay  *bridge.AttachmentRelay
	rpc       bridge.RPCClient
	rpcRelay  *bridge.RPCRelay
	conv      *convert.Converter
	attachSem chan struct{}

	services       []Service
	actionHandlers map[string]ActionHandler
	actionOrder    []string
}

func New(cfg config.Config, st *store.Store, logger *slog.Logger, now func() time.Time, version string) *Server {
	if now == nil {
		now = time.Now
	}
	if version == "" {
		version = "dev"
	}
	s := &Server{
		cfg:            cfg,
		store:          st,
		log:            logger,
		now:            now,
		version:        version,
		syncHash:       sha256.Sum256([]byte(cfg.SyncSecret)),
		apiHash:        sha256.Sum256([]byte(cfg.APISecret)),
		sem:            make(chan struct{}, maxConcurrent),
		conv:           convert.New(logger),
		attachSem:      make(chan struct{}, 2),
		actionHandlers: map[string]ActionHandler{},
	}
	if cfg.BridgeWebAppURL != "" {
		wc := bridge.NewWebAppClient(cfg.BridgeWebAppURL, cfg.BridgeWebAppSecret, cfg.AttachmentFetchTimeout, now)
		s.fetcher = wc
		s.rpc = wc
	} else {
		s.attRelay = bridge.NewAttachmentRelay(now)
		s.fetcher = s.attRelay
		s.rpcRelay = bridge.NewRPCRelay(now)
		if cfg.AttachmentFetchTimeout > 0 {
			s.rpcRelay.Timeout = cfg.AttachmentFetchTimeout
		}
		s.rpc = s.rpcRelay
	}
	return s
}

// Deps exposes the core dependencies for constructing a Service.
func (s *Server) Deps() Deps {
	return Deps{
		Cfg:               s.cfg,
		Store:             s.store,
		Log:               s.log,
		Now:               s.now,
		Version:           s.version,
		AttachmentFetcher: s.fetcher,
		AttachmentRelay:   s.attRelay,
		RPC:               s.rpc,
		RPCRelay:          s.rpcRelay,
		Converter:         s.conv,
		AttachSem:         s.attachSem,
	}
}

// SetAttachmentFetcher overrides the attachment fetcher (for tests).
func (s *Server) SetAttachmentFetcher(f bridge.AttachmentFetcher) { s.fetcher = f }

// SetRPCClient overrides the generic RPC client (for tests).
func (s *Server) SetRPCClient(c bridge.RPCClient) { s.rpc = c }

// BridgeMode describes whether on-demand Apps Script calls use the web app or poll relay.
func (s *Server) BridgeMode() string { return s.fetcher.Mode() }

// Converter returns the shared file converter (exposed for tests).
func (s *Server) Converter() *convert.Converter { return s.conv }

// Register attaches a Google Workspace service module to the server.
func (s *Server) Register(ctx context.Context, svc Service) error {
	if err := svc.RegisterStore(ctx, s.store); err != nil {
		return fmt.Errorf("service %s store: %w", svc.Name(), err)
	}
	svc.RegisterActions(s)
	s.services = append(s.services, svc)
	return nil
}

func (s *Server) RegisterAction(actionType string, h ActionHandler) {
	if _, dup := s.actionHandlers[actionType]; !dup {
		s.actionOrder = append(s.actionOrder, actionType)
	}
	s.actionHandlers[actionType] = h
}

func (s *Server) ServiceNames() []string {
	out := make([]string, 0, len(s.services))
	for _, svc := range s.services {
		out = append(out, svc.Name())
	}
	return out
}

func (s *Server) nowMS() int64 { return s.now().UnixMilli() }

type muxRegistrar struct {
	s   *Server
	mux *http.ServeMux
}

func (r muxRegistrar) HandleSync(pattern string, maxBody int64, h http.HandlerFunc) {
	r.mux.Handle(pattern, r.s.guard(roleSync, maxBody, h))
}

func (r muxRegistrar) HandleClient(pattern string, maxBody int64, h http.HandlerFunc) {
	r.mux.Handle(pattern, r.s.guard(roleClient, maxBody, h))
}

func (r muxRegistrar) StoreError(w http.ResponseWriter, req *http.Request, err error) {
	r.s.StoreError(w, req, err)
}

// Routes returns the HTTP handler for the Apps Script sync API + local client API.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)

	// Core Apps Script routes (SYNC_SECRET).
	mux.Handle("GET /v1/sync/ping", s.guard(roleSync, 0, s.handlePing))
	mux.Handle("POST /v1/actions/poll", s.guard(roleSync, MaxSmallBody, s.handlePoll))
	mux.Handle("POST /v1/actions/{id}/complete", s.guard(roleSync, MaxSmallBody, s.handleComplete))
	mux.Handle("POST /v1/actions/{id}/fail", s.guard(roleSync, MaxSmallBody, s.handleFail))
	mux.Handle("POST /v1/attachments/relay/{id}", s.guard(roleSync, bridge.RelayMaxBody(max(s.cfg.AttachmentMaxBytes, 1<<10)), s.handleAttachmentRelayUpload))
	mux.Handle("POST /v1/rpc/relay/{id}", s.guard(roleSync, bridge.RelayMaxBody(max(s.cfg.AttachmentMaxBytes, 1<<10)), s.handleRPCRelayUpload))

	// Core local client routes (API_SECRET; refused through Cloudflare unless ALLOW_REMOTE_CLIENT_API).
	mux.Handle("POST /v1/actions", s.guard(roleClient, MaxActionRequestBody, s.handleCreateAction))
	mux.Handle("GET /v1/actions", s.guard(roleClient, 0, s.handleListActions))
	mux.Handle("GET /v1/actions/{id}", s.guard(roleClient, 0, s.handleGetAction))
	mux.Handle("POST /v1/actions/{id}/cancel", s.guard(roleClient, MaxSmallBody, s.handleCancel))

	// Service-specific routes (Gmail, Drive, Docs, Slides, ...).
	reg := muxRegistrar{s: s, mux: mux}
	for _, svc := range s.services {
		svc.RegisterRoutes(reg)
	}

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s.middleware(mux)
}

// MCPRoutes returns the Streamable HTTP MCP handler combining all registered services.
func (s *Server) MCPRoutes() http.Handler {
	reg := mcp.NewRegistry()
	for _, svc := range s.services {
		svc.RegisterMCP(reg)
	}
	return mcp.NewHandler(mcp.Options{
		ServerName:  s.cfg.MCPServerName,
		ServerTitle: s.cfg.MCPServerTitle,
		Version:     s.version,
		Logger:      s.log,
		Registry:    reg,
		Health:      s.handleHealth,
		MarkQuiet:   MarkQuiet,
		Middleware:  s.middleware,
		BadQueryErr: store.ErrBadQuery,
	})
}

// ---------------------------------------------------------------------------
// Middleware & auth

func clientVia(r *http.Request) string {
	if ip := r.Header.Get("Cf-Connecting-Ip"); ip != "" {
		return "cf:" + ip
	}
	return "local"
}

func viaProxy(r *http.Request) bool {
	for _, h := range []string{"Cf-Connecting-Ip", "Cf-Ray", "Cf-Warp-Tag-Id", "X-Forwarded-For", "Forwarded"} {
		if r.Header.Get(h) != "" {
			return true
		}
	}
	return false
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		default:
			w.Header().Set("Retry-After", "5")
			WriteError(sw, http.StatusServiceUnavailable, "busy", "too many concurrent requests")
			s.log.Warn("http busy", "method", r.Method, "path", r.URL.Path, "via", clientVia(r))
			return
		}
		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				s.log.Error("panic", "method", r.Method, "path", r.URL.Path, "err", fmt.Sprint(rec))
				if !sw.wrote {
					WriteError(sw, http.StatusInternalServerError, "internal", "internal error")
				}
			}
			level := slog.LevelInfo
			if sw.quiet && sw.status < 400 {
				level = slog.LevelDebug
			}
			s.log.Log(r.Context(), level, "http", "method", r.Method, "path", r.URL.Path, "status", sw.status,
				"ms", time.Since(start).Milliseconds(), "in", r.ContentLength, "out", sw.bytes, "via", clientVia(r))
		}()
		next.ServeHTTP(sw, r)
	})
}

func (s *Server) authorized(r *http.Request, want role) bool {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(h[len(prefix):])))
	expected := s.syncHash
	if want == roleClient {
		expected = s.apiHash
	}
	return subtle.ConstantTimeCompare(sum[:], expected[:]) == 1
}

func (s *Server) logAuthFailure(r *http.Request) {
	s.authLogMu.Lock()
	defer s.authLogMu.Unlock()
	if time.Since(s.authLogLast) < 10*time.Second {
		s.authLogSkip++
		return
	}
	s.log.Warn("auth rejected", "method", r.Method, "path", r.URL.Path, "via", clientVia(r), "suppressed", s.authLogSkip)
	s.authLogLast, s.authLogSkip = time.Now(), 0
}

func (s *Server) guard(want role, maxBody int64, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r, want) {
			s.logAuthFailure(r)
			w.Header().Set("WWW-Authenticate", `Bearer realm="gws-mcp"`)
			WriteError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
			return
		}
		if want == roleClient && !s.cfg.AllowRemoteAPI && viaProxy(r) {
			WriteError(w, http.StatusForbidden, "local_only", "this endpoint is only available from the server itself")
			return
		}
		if r.Method == http.MethodPost && HasBody(r) {
			mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mt != "application/json" {
				WriteError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
				return
			}
		}
		if maxBody > 0 && r.ContentLength > maxBody {
			WriteError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("request body exceeds %d bytes", maxBody))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, max(maxBody, 1))
		h(w, r)
	})
}

// ---------------------------------------------------------------------------
// Core handlers: health, ping, action queue, relays

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	MarkQuiet(w)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		s.log.Error("health check failed", "err", err.Error())
		WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false})
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"role":       "sync",
		"version":    s.version,
		"services":   s.ServiceNames(),
		"serverTime": s.now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handlePoll(w http.ResponseWriter, r *http.Request) {
	req := struct {
		Limit int `json:"limit"`
	}{Limit: 5}
	if HasBody(r) {
		if err := DecodeJSON(r.Body, &req); err != nil {
			BadRequest(w, err)
			return
		}
	}
	if req.Limit < 1 || req.Limit > 20 {
		BadRequest(w, errors.New("limit must be between 1 and 20"))
		return
	}
	actions, err := s.store.ClaimActions(r.Context(), req.Limit, s.nowMS(), s.cfg.ActionLease)
	if err != nil {
		s.StoreError(w, r, err)
		return
	}
	for _, a := range actions {
		s.log.Info("action claimed", "id", a.ID, "service", a.Service, "type", a.Type, "attempt", a.Attempt)
	}
	out := map[string]any{"actions": actions, "serverTime": s.now().UTC().Format(time.RFC3339)}
	if s.attRelay != nil {
		if reqs := s.attRelay.Claim(3); len(reqs) > 0 {
			out["attachmentRequests"] = reqs
			s.log.Info("attachment requests claimed", "count", len(reqs))
		}
	}
	if s.rpcRelay != nil {
		if reqs := s.rpcRelay.Claim(3); len(reqs) > 0 {
			out["rpcRequests"] = reqs
			s.log.Info("rpc requests claimed", "count", len(reqs))
		}
	}
	if out["attachmentRequests"] == nil && out["rpcRequests"] == nil && len(actions) == 0 {
		MarkQuiet(w)
	}
	WriteJSON(w, http.StatusOK, out)
}

func (s *Server) handleComplete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClaimID string          `json:"claimId"`
		Result  json.RawMessage `json:"result"`
	}
	if HasBody(r) {
		if err := DecodeJSON(r.Body, &req); err != nil {
			BadRequest(w, err)
			return
		}
	}
	actionID := r.PathValue("id")
	existing, err := s.store.GetAction(r.Context(), actionID)
	if err != nil {
		s.StoreError(w, r, err)
		return
	}
	if len(bytes.TrimSpace(req.Result)) > 0 {
		if h, ok := s.actionHandlers[existing.Type]; ok {
			if err := h.ValidateResult(req.Result); err != nil {
				BadRequest(w, err)
				return
			}
		}
	}
	a, already, err := s.store.CompleteAction(r.Context(), actionID, req.Result, s.nowMS())
	if err != nil {
		s.StoreError(w, r, err)
		return
	}
	if !already {
		s.log.Info("action done", "id", a.ID, "service", a.Service, "type", a.Type, "attempts", a.Attempts)
	}
	WriteJSON(w, http.StatusOK, map[string]any{"action": a, "alreadyDone": already})
}

func (s *Server) handleFail(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClaimID   string `json:"claimId"`
		Error     string `json:"error"`
		Retryable bool   `json:"retryable"`
	}
	if err := DecodeJSON(r.Body, &req); err != nil {
		BadRequest(w, err)
		return
	}
	if req.ClaimID == "" || strings.TrimSpace(req.Error) == "" {
		BadRequest(w, errors.New("claimId and error are required"))
		return
	}
	a, err := s.store.FailAction(r.Context(), r.PathValue("id"), req.ClaimID, req.Error, req.Retryable, s.nowMS())
	if err != nil {
		s.StoreError(w, r, err)
		return
	}
	s.log.Warn("action attempt failed", "id", a.ID, "service", a.Service, "type", a.Type, "attempt", a.Attempts,
		"retryable", req.Retryable, "status", a.Status)
	WriteJSON(w, http.StatusOK, map[string]any{"action": a})
}

func (s *Server) handleCreateAction(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		BadRequest(w, err)
		return
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		BadRequest(w, errors.New("request body is empty"))
		return
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		BadRequest(w, fmt.Errorf("invalid JSON: %w", err))
		return
	}
	h, ok := s.actionHandlers[head.Type]
	if !ok {
		BadRequest(w, fmt.Errorf("type must be %s", s.validActionTypesText()))
		return
	}
	parsed, err := h.Parse(raw)
	if err != nil {
		BadRequest(w, err)
		return
	}
	a, created, err := s.store.CreateAction(r.Context(), parsed.Service, parsed.Type, parsed.Payload, parsed.IdempotencyKey, s.cfg.ActionMaxAttempts, s.nowMS(), parsed.NotBefore)
	if err != nil {
		s.StoreError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
		s.log.Info("action queued", "id", a.ID, "service", a.Service, "type", a.Type)
	}
	WriteJSON(w, status, map[string]any{"action": a, "created": created})
}

func (s *Server) validActionTypesText() string {
	if len(s.actionOrder) == 0 {
		return "(no action types registered)"
	}
	quoted := make([]string, len(s.actionOrder))
	for i, t := range s.actionOrder {
		quoted[i] = `"` + t + `"`
	}
	if len(quoted) == 1 {
		return quoted[0]
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
}

var actionStatuses = map[string]bool{"pending": true, "claimed": true, "done": true, "failed": true, "cancelled": true}

func (s *Server) handleListActions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := q.Get("status")
	if status != "" && !actionStatuses[status] {
		BadRequest(w, errors.New("status must be one of pending, claimed, done, failed, cancelled"))
		return
	}
	limit, err := IntParam(q, "limit", 50, 1, 200)
	if err != nil {
		BadRequest(w, err)
		return
	}
	list, err := s.store.ListServiceActions(r.Context(), q.Get("service"), status, limit)
	if err != nil {
		s.StoreError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"actions": list})
}

func (s *Server) handleGetAction(w http.ResponseWriter, r *http.Request) {
	a, err := s.store.GetAction(r.Context(), r.PathValue("id"))
	if err != nil {
		s.StoreError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"action": a})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	a, err := s.store.CancelAction(r.Context(), r.PathValue("id"), s.nowMS())
	if err != nil {
		s.StoreError(w, r, err)
		return
	}
	s.log.Info("action cancelled", "id", a.ID)
	WriteJSON(w, http.StatusOK, map[string]any{"action": a})
}

func (s *Server) handleAttachmentRelayUpload(w http.ResponseWriter, r *http.Request) {
	if s.attRelay == nil {
		WriteError(w, http.StatusNotFound, "not_found", "attachment relay is off (BRIDGE_WEBAPP_URL / ATTACHMENT_FETCH_URL is set)")
		return
	}
	var up struct {
		OK       bool   `json:"ok"`
		Data     string `json:"data"`
		Size     int64  `json:"size"`
		MimeType string `json:"mimeType"`
		Filename string `json:"filename"`
		Error    struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := DecodeJSON(r.Body, &up); err != nil {
		BadRequest(w, err)
		return
	}
	var data []byte
	var fetchErr error
	if up.OK {
		var err error
		data, err = base64.StdEncoding.DecodeString(up.Data)
		up.Data = ""
		if err != nil || int64(len(data)) != up.Size {
			BadRequest(w, errors.New("data: invalid base64 or size mismatch"))
			return
		}
	} else {
		fetchErr = bridge.GmailAttachmentError(up.Error.Code, convert.TruncateUTF8(up.Error.Message, 300))
	}
	switch err := s.attRelay.Deliver(r.PathValue("id"), data, fetchErr); {
	case errors.Is(err, bridge.ErrRelayGone):
		WriteError(w, http.StatusGone, "gone", err.Error())
	case err != nil:
		WriteError(w, http.StatusNotFound, "not_found", "no such attachment request")
	default:
		WriteJSON(w, http.StatusOK, map[string]any{"delivered": true})
	}
}

func (s *Server) handleRPCRelayUpload(w http.ResponseWriter, r *http.Request) {
	if s.rpcRelay == nil {
		WriteError(w, http.StatusNotFound, "not_found", "rpc relay is off (BRIDGE_WEBAPP_URL is set)")
		return
	}
	var up struct {
		OK       bool            `json:"ok"`
		Result   json.RawMessage `json:"result"`
		Data     string          `json:"data"`
		Size     int64           `json:"size"`
		MimeType string          `json:"mimeType"`
		Filename string          `json:"filename"`
		Error    struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := DecodeJSON(r.Body, &up); err != nil {
		BadRequest(w, err)
		return
	}
	var res *bridge.RPCResult
	var rpcErr error
	if up.OK {
		res = &bridge.RPCResult{Result: up.Result, MimeType: up.MimeType, Filename: up.Filename}
		if up.Data != "" {
			data, err := base64.StdEncoding.DecodeString(up.Data)
			up.Data = ""
			if err != nil || (up.Size > 0 && int64(len(data)) != up.Size) {
				BadRequest(w, errors.New("data: invalid base64 or size mismatch"))
				return
			}
			res.Data = data
		}
	} else {
		rpcErr = bridge.GASError(up.Error.Code, convert.TruncateUTF8(up.Error.Message, 300))
	}
	switch err := s.rpcRelay.Deliver(r.PathValue("id"), res, rpcErr); {
	case errors.Is(err, bridge.ErrRelayGone):
		WriteError(w, http.StatusGone, "gone", err.Error())
	case err != nil:
		WriteError(w, http.StatusNotFound, "not_found", "no such rpc request")
	default:
		WriteJSON(w, http.StatusOK, map[string]any{"delivered": true})
	}
}

// Package gapitest is an in-memory stand-in for apps-script/Workspace.gs and
// the Google REST APIs behind it, for testing Workspace service modules.
//
//	f := gapitest.New(t)
//	f.On("GET", gapi.Drive, "/files/{id}", func(r *gapitest.Req) any {
//		return map[string]any{"id": r.Param("id"), "name": "Notes"}
//	})
//	client := gapi.New(f, 10<<20)
//
// Handlers return a JSON-encodable value (HTTP 200), nil (HTTP 204), []byte
// (a download), or a Reply built with Status, Error or Bytes.
package gapitest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/bridge"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
)

// Req is one REST request as Workspace.gs would receive it.
type Req struct {
	API      string
	Method   string
	Path     string
	Query    url.Values
	Body     json.RawMessage
	Media    *gapi.Media
	Download bool
	Follow   string
	Headers  map[string]string
	params   map[string]string
}

// Param returns a {name} path segment (unescaped).
func (r *Req) Param(name string) string { return r.params[name] }

// Decode unmarshals the JSON body.
func (r *Req) Decode(v any) error { return json.Unmarshal(r.Body, v) }

// BodyMap returns the JSON body as a map (nil when absent).
func (r *Req) BodyMap() map[string]any {
	var m map[string]any
	_ = json.Unmarshal(r.Body, &m)
	return m
}

// MediaBytes returns the decoded upload content.
func (r *Req) MediaBytes() []byte {
	if r.Media == nil {
		return nil
	}
	b, _ := base64.StdEncoding.DecodeString(r.Media.Data)
	return b
}

func (r *Req) String() string {
	s := r.Method + " " + r.API + " " + r.Path
	if len(r.Query) > 0 {
		s += "?" + r.Query.Encode()
	}
	return s
}

// Reply is an explicit response.
type Reply struct {
	Status   int
	Body     any
	Data     []byte
	MimeType string
	Filename string
	isData   bool
}

// Status replies with a status and JSON body.
func Status(code int, body any) Reply { return Reply{Status: code, Body: body} }

// Error replies with a Google API error envelope.
func Error(code int, reason, message string) Reply {
	status := map[int]string{400: "INVALID_ARGUMENT", 401: "UNAUTHENTICATED", 403: "PERMISSION_DENIED", 404: "NOT_FOUND",
		409: "ALREADY_EXISTS", 429: "RESOURCE_EXHAUSTED", 500: "INTERNAL"}[code]
	return Reply{Status: code, Body: map[string]any{"error": map[string]any{
		"code": code, "message": message, "status": status,
		"errors": []map[string]any{{"reason": reason, "message": message}},
	}}}
}

// NotCompleted is a batch item Apps Script could not perform (network error):
// it may or may not have reached Google.
func NotCompleted(msg string) Reply { return Reply{Status: -1, Body: msg} }

// TooLarge is a batch item Google performed (answering httpStatus) whose
// answer was too large for Apps Script to return.
func TooLarge(httpStatus int) Reply { return Reply{Status: -2, Body: httpStatus} }

// Bytes replies with downloaded content.
func Bytes(data []byte, mimeType, filename string) Reply {
	return Reply{Status: 200, Data: data, MimeType: mimeType, Filename: filename, isData: true}
}

// Handler answers one request.
type Handler func(r *Req) any

// RPCHandler answers a non-REST Apps Script RPC method (e.g. "forms.get").
type RPCHandler func(params json.RawMessage) (any, error)

type route struct {
	method, api string
	segs        []string
	h           Handler
}

// Fake implements bridge.RPCClient.
type Fake struct {
	t      testing.TB
	mu     sync.Mutex
	routes []route
	rpcs   map[string]RPCHandler
	reqs   []*Req
	calls  []string
	// Unmatched requests normally fail the test; set to answer them with 404.
	AllowUnmatched bool
}

// New returns an empty fake.
func New(t testing.TB) *Fake { return &Fake{t: t, rpcs: map[string]RPCHandler{}} }

// On registers a REST handler. Path segments written {name} match any one
// segment, and a final {name...} matches the rest of the path.
func (f *Fake) On(method, api, pattern string, h Handler) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = append(f.routes, route{method: method, api: api, segs: strings.Split(strings.Trim(pattern, "/"), "/"), h: h})
	return f
}

// OnRPC registers a non-REST RPC method handler.
func (f *Fake) OnRPC(method string, h RPCHandler) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rpcs[method] = h
	return f
}

// Requests returns every REST request received so far.
func (f *Fake) Requests() []*Req {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*Req(nil), f.reqs...)
}

// Calls returns the RPC method names called so far (one per round trip).
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// Find returns the requests with the given method, API and path prefix.
func (f *Fake) Find(method, api, pathPrefix string) []*Req {
	var out []*Req
	for _, r := range f.Requests() {
		if r.Method == method && r.API == api && strings.HasPrefix(r.Path, pathPrefix) {
			out = append(out, r)
		}
	}
	return out
}

// Last returns the most recent REST request (nil if none).
func (f *Fake) Last() *Req {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		return nil
	}
	return f.reqs[len(f.reqs)-1]
}

// Reset forgets recorded requests.
func (f *Fake) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs, f.calls = nil, nil
}

func (f *Fake) Mode() string { return "fake" }

type wireReq struct {
	API      string            `json:"api"`
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Query    url.Values        `json:"query"`
	Body     json.RawMessage   `json:"body"`
	Media    *gapi.Media       `json:"media"`
	Download bool              `json:"download"`
	Follow   string            `json:"follow"`
	Headers  map[string]string `json:"headers"`
}

// Call implements bridge.RPCClient.
func (f *Fake) Call(ctx context.Context, method string, params any, maxBytes int64) (*bridge.RPCResult, error) {
	raw, err := bridge.MarshalParams(params)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, method)
	rpc := f.rpcs[method]
	f.mu.Unlock()
	if method != gapi.MethodRequest {
		if rpc == nil {
			return nil, bridge.GASError("unknown_method", method)
		}
		out, err := rpc(raw)
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		return &bridge.RPCResult{Result: b}, nil
	}
	var p struct {
		Request  *wireReq  `json:"request"`
		Requests []wireReq `json:"requests"`
		Parallel bool      `json:"parallel"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("gapitest: bad params: %w", err)
	}
	if p.Request != nil {
		rep := f.serve(p.Request)
		if (p.Request.Download || p.Request.Follow != "") && rep.isData && rep.Status < 300 {
			if int64(len(rep.Data)) > maxBytes {
				return nil, bridge.GASError("too_large", "")
			}
			if len(rep.Data) > 0 {
				return &bridge.RPCResult{Data: rep.Data, MimeType: rep.MimeType, Filename: rep.Filename}, nil
			}
		}
		return &bridge.RPCResult{Result: wire(rep)}, nil
	}
	if len(p.Requests) > gapi.MaxBatch {
		return nil, bridge.GASError("bad_request", "too many requests")
	}
	var parts []json.RawMessage
	for i := range p.Requests {
		parts = append(parts, wire(f.serve(&p.Requests[i])))
	}
	b, _ := json.Marshal(map[string]any{"responses": parts})
	return &bridge.RPCResult{Result: b}, nil
}

func wire(rep Reply) json.RawMessage {
	if rep.Status == -2 {
		b, _ := json.Marshal(map[string]any{"status": 0, "httpStatus": rep.Body,
			"error": fmt.Sprintf("completed with HTTP %v but the response was too large to return", rep.Body)})
		return b
	}
	if rep.Status == -1 {
		b, _ := json.Marshal(map[string]any{"status": 0, "error": "not completed: " + fmt.Sprint(rep.Body)})
		return b
	}
	m := map[string]any{"status": rep.Status}
	if rep.isData {
		m["text"] = string(rep.Data)
		if rep.MimeType != "" {
			m["mimeType"] = rep.MimeType
		}
	} else if rep.Body != nil {
		m["body"] = rep.Body
	}
	b, _ := json.Marshal(m)
	return b
}

func (f *Fake) serve(w *wireReq) Reply {
	r := &Req{API: w.API, Method: w.Method, Path: w.Path, Query: w.Query, Body: w.Body, Media: w.Media,
		Download: w.Download, Follow: w.Follow, Headers: w.Headers, params: map[string]string{}}
	if r.Query == nil {
		r.Query = url.Values{}
	}
	if string(r.Body) == "null" {
		r.Body = nil
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	routes := f.routes
	f.mu.Unlock()

	segs := strings.Split(strings.Trim(r.Path, "/"), "/")
	for _, rt := range routes {
		if rt.method != r.Method || rt.api != r.API {
			continue
		}
		params, ok := match(rt.segs, segs)
		if !ok {
			continue
		}
		r.params = params
		return toReply(rt.h(r))
	}
	if !f.AllowUnmatched {
		f.t.Errorf("gapitest: no handler for %s", r)
	}
	return Error(404, "notFound", "fake: no handler for "+r.String())
}

func match(pattern, segs []string) (map[string]string, bool) {
	params := map[string]string{}
	for i, p := range pattern {
		if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "...}") {
			rest := strings.Join(segs[min(i, len(segs)):], "/")
			v, err := url.PathUnescape(rest)
			if err != nil {
				return nil, false
			}
			params[p[1:len(p)-4]] = v
			return params, true
		}
		if i >= len(segs) {
			return nil, false
		}
		if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") {
			v, err := url.PathUnescape(segs[i])
			if err != nil {
				return nil, false
			}
			params[p[1:len(p)-1]] = v
			continue
		}
		if p != segs[i] {
			return nil, false
		}
	}
	return params, len(pattern) == len(segs)
}

func toReply(v any) Reply {
	switch x := v.(type) {
	case Reply:
		if x.Status == 0 {
			x.Status = 200
		}
		return x
	case []byte:
		return Bytes(x, "application/octet-stream", "")
	case nil:
		return Reply{Status: 204}
	default:
		return Reply{Status: 200, Body: x}
	}
}

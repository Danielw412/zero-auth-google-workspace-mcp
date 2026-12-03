// Package gapi calls Google Workspace REST APIs (Drive, Docs, Sheets, Slides,
// Calendar, Tasks, People, Gmail labels/filters) through the Apps Script bridge.
//
// The backend never holds Google credentials: every request is sent as a signed
// v2 RPC ("api.request") to apps-script/Workspace.gs, which performs it with
// UrlFetchApp and the script owner's OAuth token and returns the status and body.
// Only the API base URLs known to Workspace.gs are reachable.
package gapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/bridge"
)

// RPC methods implemented by apps-script/Workspace.gs.
const (
	MethodRequest = "api.request"
)

// API names understood by Workspace.gs (each maps to one base URL there).
const (
	Drive       = "drive"        // https://www.googleapis.com/drive/v3
	DriveUpload = "drive_upload" // https://www.googleapis.com/upload/drive/v3
	Docs        = "docs"         // https://docs.googleapis.com/v1
	Sheets      = "sheets"       // https://sheets.googleapis.com/v4
	Slides      = "slides"       // https://slides.googleapis.com/v1
	Calendar    = "calendar"     // https://www.googleapis.com/calendar/v3
	Tasks       = "tasks"        // https://tasks.googleapis.com/tasks/v1
	People      = "people"       // https://people.googleapis.com/v1
	Gmail       = "gmail"        // https://gmail.googleapis.com/gmail/v1/users/me (labels and settings only)
	Forms       = "forms"        // https://forms.googleapis.com/v1
)

var apiNames = map[string]string{
	Drive: "Google Drive", DriveUpload: "Google Drive", Docs: "Google Docs", Sheets: "Google Sheets",
	Slides: "Google Slides", Calendar: "Google Calendar", Tasks: "Google Tasks", People: "Google People (Contacts)",
	Gmail: "Gmail", Forms: "Google Forms",
}

// advancedService names the Apps Script advanced service whose presence in
// appsscript.json enables each API in the script's Google Cloud project.
var advancedService = map[string]string{
	Drive: "Drive API (v3)", DriveUpload: "Drive API (v3)", Docs: "Google Docs API", Sheets: "Google Sheets API",
	Slides: "Google Slides API", Calendar: "Google Calendar API", Tasks: "Tasks API", People: "People API",
	Gmail: "Gmail API",
}

// DisplayName is the product name used in messages ("Google Drive").
func DisplayName(api string) string {
	if n := apiNames[api]; n != "" {
		return n
	}
	return api
}

// Media is file content to upload (Drive). Exactly one of Data or URL is set.
type Media struct {
	// Data is the base64-encoded content.
	Data string `json:"data,omitempty"`
	// URL is an https:// address Apps Script downloads the content from.
	URL      string `json:"url,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// MediaBytes wraps raw bytes for upload.
func MediaBytes(b []byte, mimeType string) *Media {
	return &Media{Data: base64.StdEncoding.EncodeToString(b), MimeType: mimeType}
}

// Request is one REST call. Path is relative to the API's base URL and must
// already be escaped (use Path).
type Request struct {
	API    string     `json:"api"`
	Method string     `json:"method"`
	Path   string     `json:"path"`
	Query  url.Values `json:"query,omitempty"`
	Body   any        `json:"body,omitempty"`
	// Media uploads content (API DriveUpload). With a Body the upload is
	// multipart (Body is the file metadata); without one it is a media upload.
	Media *Media `json:"media,omitempty"`
	// Download returns the raw response bytes (alt=media, export) instead of JSON.
	Download bool `json:"download,omitempty"`
	// Follow names a JSON response field holding a googleusercontent.com URL
	// (e.g. a Slides thumbnail's "contentUrl") whose bytes are returned instead.
	Follow string `json:"follow,omitempty"`
	// Headers are extra request headers. Workspace.gs forwards only
	// X-Goog-Drive-Resource-Keys (see ResourceKeyHeader).
	Headers map[string]string `json:"headers,omitempty"`
	// ReadOnly marks a request that changes nothing although it is not a GET
	// (e.g. Calendar POST /freeBusy), so a relayed result is never reused.
	ReadOnly bool `json:"-"`
}

// ResourceKeyHeader carries Drive resource keys ("fileId/resourceKey,...") for
// link-shared files the user has not opened before.
const ResourceKeyHeader = "X-Goog-Drive-Resource-Keys"

// Response is the answer to one Request.
type Response struct {
	API    string
	Status int
	// Body is the JSON response body (nil for empty or non-JSON bodies).
	Body json.RawMessage
	// Text is a non-JSON response body.
	Text string
	// Data, MimeType and Filename are set for Download and Follow requests.
	Data     []byte
	MimeType string
	Filename string
	// HTTPStatus is set on a batch item with Status 0 when Google answered
	// (HTTPStatus) but the answer was too large to return.
	HTTPStatus int
	// Write is set when the request could change data (not a read).
	Write bool
}

// Err returns an *Error when the status is not 2xx.
func (r *Response) Err() error {
	if r.Status >= 200 && r.Status < 300 {
		return nil
	}
	e := newError(r.API, r.Status, r.Body, r.Text)
	e.Write = r.Write
	e.HTTPStatus = r.HTTPStatus
	return e
}

// Outcome says whether a write took effect.
type Outcome int

const (
	// Done: Google accepted it (2xx), even if the answer was lost to size.
	Done Outcome = iota + 1
	// Failed: Google refused it (4xx other than 408), so nothing changed.
	Failed
	// Unknown: it may or may not have been applied (not performed for sure,
	// timeout, 408 or 5xx).
	Unknown
)

// Outcome classifies the response of a write.
func (r *Response) Outcome() Outcome {
	return OutcomeOf(r.Status, r.HTTPStatus)
}

// OutcomeOf classifies a status (and, for Status 0, the HTTP status Google answered with).
func OutcomeOf(status, httpStatus int) Outcome {
	if status == 0 {
		status = httpStatus
	}
	switch {
	case status >= 200 && status < 300:
		return Done
	case status >= 400 && status < 500 && status != 408:
		return Failed
	}
	return Unknown
}

// ErrOutcome classifies an error returned for a write: a Google refusal is
// Failed; transport errors, timeouts and 408/5xx are Unknown.
func ErrOutcome(err error) Outcome {
	if err == nil {
		return Done
	}
	var e *Error
	if errors.As(err, &e) {
		return OutcomeOf(e.Status, e.HTTPStatus)
	}
	return Unknown
}

// Decode unmarshals the JSON body into out (no-op when out is nil or the
// response is empty). A non-JSON answer is an error.
func (r *Response) Decode(out any) error {
	if out == nil {
		return nil
	}
	if len(r.Body) == 0 {
		if strings.TrimSpace(r.Text) != "" {
			return fmt.Errorf("%s: expected JSON, got %s (%d bytes)", DisplayName(r.API), r.MimeType, len(r.Text))
		}
		return nil
	}
	if err := json.Unmarshal(r.Body, out); err != nil {
		return fmt.Errorf("%s: decode response: %w", DisplayName(r.API), err)
	}
	return nil
}

// Client sends REST requests through the Apps Script bridge.
type Client struct {
	rpc      bridge.RPCClient
	maxBytes int64
}

// New returns a client; maxBytes caps downloaded files and JSON responses.
func New(rpc bridge.RPCClient, maxBytes int64) *Client {
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	return &Client{rpc: rpc, maxBytes: maxBytes}
}

// MaxBytes is the largest response the client accepts.
func (c *Client) MaxBytes() int64 { return c.maxBytes }

// Mode describes the bridge transport (web app or relay).
func (c *Client) Mode() string { return c.rpc.Mode() }

type wireResponse struct {
	Status   int             `json:"status"`
	Body     json.RawMessage `json:"body,omitempty"`
	Text     string          `json:"text,omitempty"`
	MimeType string          `json:"mimeType,omitempty"`
	// Error is set (with Status 0) for a batched request Apps Script could not
	// perform; it may or may not have reached Google.
	Error      string `json:"error,omitempty"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
}

// readOnly reports whether every request only reads (GET without upload).
func readOnly(reqs ...*Request) bool {
	for _, r := range reqs {
		if !r.ReadOnly && (r.Method != "GET" || r.Media != nil) {
			return false
		}
	}
	return true
}

func (c *Client) checkRequest(req *Request) error {
	if req == nil || req.API == "" || req.Method == "" || !strings.HasPrefix(req.Path, "/") {
		return errors.New("gapi: request needs API, Method and a Path starting with /")
	}
	if req.Media != nil && req.API != DriveUpload {
		return errors.New("gapi: media uploads must use the drive_upload API")
	}
	return nil
}

// Do performs one request. A non-2xx status is returned as *Error.
func (c *Client) Do(ctx context.Context, req *Request) (*Response, error) {
	resp, err := c.do(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return resp, err
	}
	return resp, nil
}

func (c *Client) do(ctx context.Context, req *Request) (*Response, error) {
	if err := c.checkRequest(req); err != nil {
		return nil, err
	}
	countCall(ctx)
	if readOnly(req) {
		ctx = bridge.Fresh(ctx) // never reuse an earlier read's result
	}
	res, err := c.rpc.Call(ctx, MethodRequest, map[string]any{"request": req}, c.maxBytes)
	if err != nil {
		return nil, err
	}
	out := &Response{API: req.API, Write: !readOnly(req)}
	if res.Data != nil || ((req.Download || req.Follow != "") && len(res.Result) == 0) {
		out.Status, out.Data, out.MimeType, out.Filename = 200, res.Data, res.MimeType, res.Filename
		if out.Data == nil {
			out.Data = []byte{}
		}
		return out, nil
	}
	var w wireResponse
	if err := json.Unmarshal(res.Result, &w); err != nil {
		return nil, fmt.Errorf("%s: invalid bridge response: %w", DisplayName(req.API), err)
	}
	if w.Status == 0 {
		return nil, fmt.Errorf("%s: bridge response without status (Apps Script Workspace.gs out of date?)", DisplayName(req.API))
	}
	out.Status, out.Body, out.Text, out.MimeType = w.Status, w.Body, w.Text, w.MimeType
	if string(out.Body) == "null" {
		out.Body = nil
	}
	if (req.Download || req.Follow != "") && out.Status >= 200 && out.Status < 300 {
		out.Data = []byte(out.Text) // an empty (or tiny text) download
	}
	return out, nil
}

// Batch performs several requests in one Apps Script call (one round trip).
// With parallel, Apps Script issues them concurrently (UrlFetchApp.fetchAll);
// otherwise in order. Per-request failures are reported by Response.Err.
// Downloads and uploads cannot be batched.
func (c *Client) Batch(ctx context.Context, parallel bool, reqs ...*Request) ([]*Response, error) {
	if len(reqs) == 0 {
		return nil, nil
	}
	countCall(ctx)
	if len(reqs) > MaxBatch {
		return nil, fmt.Errorf("gapi: at most %d requests per batch", MaxBatch)
	}
	for _, r := range reqs {
		if err := c.checkRequest(r); err != nil {
			return nil, err
		}
		if r.Download || r.Media != nil || r.Follow != "" {
			return nil, errors.New("gapi: downloads and uploads cannot be batched")
		}
	}
	if readOnly(reqs...) {
		ctx = bridge.Fresh(ctx)
	}
	res, err := c.rpc.Call(ctx, MethodRequest, map[string]any{"requests": reqs, "parallel": parallel}, c.maxBytes)
	if err != nil {
		return nil, err
	}
	var w struct {
		Responses []wireResponse `json:"responses"`
	}
	if err := json.Unmarshal(res.Result, &w); err != nil {
		return nil, fmt.Errorf("gapi batch: invalid bridge response: %w", err)
	}
	if len(w.Responses) != len(reqs) {
		return nil, fmt.Errorf("gapi batch: got %d responses for %d requests", len(w.Responses), len(reqs))
	}
	out := make([]*Response, len(reqs))
	for i, r := range w.Responses {
		out[i] = &Response{API: reqs[i].API, Status: r.Status, Body: r.Body, Text: r.Text, MimeType: r.MimeType, Write: !readOnly(reqs[i])}
		if r.Status == 0 {
			out[i].Text, out[i].HTTPStatus = r.Error, r.HTTPStatus
		}
		if string(out[i].Body) == "null" {
			out[i].Body = nil
		}
	}
	return out, nil
}

// MaxBatch is the most requests Workspace.gs accepts in one batch.
const MaxBatch = 50

// JSON performs a request with a JSON body and decodes the JSON answer into out.
func (c *Client) JSON(ctx context.Context, method, api, path string, query url.Values, body, out any) error {
	resp, err := c.Do(ctx, &Request{API: api, Method: method, Path: path, Query: query, Body: body})
	if err != nil {
		return err
	}
	return resp.Decode(out)
}

func (c *Client) Get(ctx context.Context, api, path string, query url.Values, out any) error {
	return c.JSON(ctx, "GET", api, path, query, nil, out)
}

func (c *Client) Post(ctx context.Context, api, path string, query url.Values, body, out any) error {
	if body == nil {
		body = map[string]any{}
	}
	return c.JSON(ctx, "POST", api, path, query, body, out)
}

func (c *Client) Patch(ctx context.Context, api, path string, query url.Values, body, out any) error {
	return c.JSON(ctx, "PATCH", api, path, query, body, out)
}

func (c *Client) Put(ctx context.Context, api, path string, query url.Values, body, out any) error {
	return c.JSON(ctx, "PUT", api, path, query, body, out)
}

func (c *Client) Delete(ctx context.Context, api, path string, query url.Values) error {
	_, err := c.Do(ctx, &Request{API: api, Method: "DELETE", Path: path, Query: query})
	return err
}

// Download fetches raw bytes (e.g. Drive alt=media or export).
func (c *Client) Download(ctx context.Context, api, path string, query url.Values) (*Response, error) {
	return c.Do(ctx, &Request{API: api, Method: "GET", Path: path, Query: query, Download: true})
}

// Upload sends file content to the Drive upload endpoint. metadata may be nil
// (media upload). method is POST (create) or PATCH (update content).
func (c *Client) Upload(ctx context.Context, method, path string, query url.Values, metadata any, media *Media, out any) error {
	resp, err := c.Do(ctx, &Request{API: DriveUpload, Method: method, Path: path, Query: query, Body: metadata, Media: media})
	if err != nil {
		return err
	}
	return resp.Decode(out)
}

// CallRead is Call for a method that only reads: a relayed result is never
// reused for a later call.
func (c *Client) CallRead(ctx context.Context, method string, params, out any) error {
	return c.Call(bridge.Fresh(ctx), method, params, out)
}

// Call invokes a non-REST Apps Script RPC method (e.g. "forms.get") and decodes
// its JSON result into out.
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	countCall(ctx)
	res, err := c.rpc.Call(ctx, method, params, c.maxBytes)
	if err != nil {
		return err
	}
	if out == nil || len(res.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(res.Result, out); err != nil {
		return fmt.Errorf("%s: invalid bridge response: %w", method, err)
	}
	return nil
}

// Path formats a URL path, escaping each argument as one path segment:
// Path("/files/%s/permissions/%s", fileID, permID).
func Path(format string, segments ...string) string {
	args := make([]any, len(segments))
	for i, s := range segments {
		args[i] = url.PathEscape(s)
	}
	return fmt.Sprintf(format, args...)
}

// Q builds query parameters from key/value pairs, skipping empty values.
func Q(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			v.Add(kv[i], kv[i+1])
		}
	}
	return v
}

// ---------------------------------------------------------------------------
// Call counting and uncertain outcomes

type counterKey struct{}

// CallCounter counts the bridge round trips made with a context.
type CallCounter struct{ n atomic.Int32 }

// N is the number of round trips so far.
func (c *CallCounter) N() int { return int(c.n.Load()) }

// WithCallCounter returns a context whose bridge round trips are counted.
func WithCallCounter(ctx context.Context) (context.Context, *CallCounter) {
	c := &CallCounter{}
	return context.WithValue(ctx, counterKey{}, c), c
}

func countCall(ctx context.Context) {
	if c, ok := ctx.Value(counterKey{}).(*CallCounter); ok {
		c.n.Add(1)
	}
}

// uncertainPhrases mark bridge errors after which a request may still run or
// may have run (as opposed to configuration errors, where nothing ran).
var uncertainPhrases = []string{"still running", "has not picked up", "did not answer within", "temporarily unavailable",
	"did not complete", "may or may not", "too many requests are waiting"}

// Uncertain reports whether err leaves it open whether Google applied the
// request: transport timeouts, relay waits, 408/5xx answers.
func Uncertain(err error) bool {
	if err == nil {
		return false
	}
	var e *Error
	if errors.As(err, &e) {
		return OutcomeOf(e.Status, e.HTTPStatus) == Unknown
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var be bridge.Error
	if errors.As(err, &be) {
		msg := strings.ToLower(be.Msg)
		for _, p := range uncertainPhrases {
			if strings.Contains(msg, p) {
				return true
			}
		}
	}
	return false
}

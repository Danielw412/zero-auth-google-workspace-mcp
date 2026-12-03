// Package bridge handles on-demand requests from the Linux backend to Google
// Apps Script (the only component holding Google credentials).
//
// Two transports are supported for both legacy Gmail attachment fetches (v1)
// and generic multi-service Workspace RPC calls (v2, for Drive, Docs, Slides, ...):
//
//   - WebApp: an HMAC-SHA256 signed POST directly to the script's deployed web app
//     (/exec URL). Answers in seconds.
//   - Relay: requests ride along on the Apps Script 1-minute action poll and
//     Apps Script posts results back over the SYNC_SECRET channel. Works even when
//     a Workspace admin blocks anonymous web app deployments.
package bridge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Error is a user-facing bridge error (implements mcp.UserFacingError).
type Error struct{ Msg string }

func (e Error) Error() string      { return e.Msg }
func (e Error) UserFacing() string { return e.Msg }

func FetchError(format string, a ...any) error { return Error{Msg: fmt.Sprintf(format, a...)} }

var (
	ErrWebAppSignIn = errors.New("web app redirected to a Google sign-in page")
	ErrRelayGone    = errors.New("nobody is waiting for this request any more")
	ErrNotFound     = errors.New("not found")
)

// GASError turns an error code reported by Apps Script into a message for the agent.
func GASError(code, msg string) error {
	switch code {
	case "not_found":
		return FetchError("Google Workspace no longer has this item (it may have been deleted): %s", msg)
	case "too_large":
		if msg != "" && !strings.Contains(msg, "configured limit") {
			return FetchError("too large: %s", msg)
		}
		return FetchError("the item is larger than the configured limit (ATTACHMENT_MAX_BYTES)")
	case "unauthorized":
		return FetchError("Apps Script rejected the request signature: BRIDGE_WEBAPP_SECRET / ATTACHMENT_FETCH_SECRET in backend.env must equal the Script Property of the same name")
	case "expired":
		return FetchError("Apps Script rejected the request as expired: this server's clock is off (check timedatectl)")
	case "replayed":
		return FetchError("Apps Script rejected a repeated request; try again")
	case "not_configured":
		return FetchError("Apps Script is not set up for on-demand requests: %s", msg)
	case "unknown_method":
		return FetchError("Apps Script does not support method %s (update Apps Script files and redeploy)", msg)
	case "unavailable":
		return FetchError("Google Workspace is temporarily unavailable (%s); try again in a minute", msg)
	}
	return FetchError("Apps Script could not complete the request: %s", msg)
}

// GmailAttachmentError preserves Gmail-specific wording for attachment errors.
func GmailAttachmentError(code, msg string) error {
	if code == "not_found" {
		return FetchError("Gmail no longer has this attachment (the email may have been deleted)")
	}
	if code == "too_large" {
		return FetchError("the attachment is larger than the limit (ATTACHMENT_MAX_BYTES)")
	}
	if code == "not_configured" {
		return FetchError("Apps Script is not set up for attachments: %s", msg)
	}
	if code == "unavailable" {
		return FetchError("Gmail is temporarily unavailable (%s); try again in a minute", msg)
	}
	if code == "unauthorized" || code == "expired" || code == "replayed" {
		return GASError(code, msg)
	}
	return FetchError("Apps Script could not download the attachment: %s", msg)
}

// ---------------------------------------------------------------------------
// Interfaces

// AttachmentFetcher downloads one Gmail attachment on demand (v1 protocol).
type AttachmentFetcher interface {
	Fetch(ctx context.Context, messageID, partID string, maxBytes int64) ([]byte, error)
	Mode() string
}

// RPCResult holds the response from a generic v2 Apps Script RPC call.
// Either Result (structured JSON) or Data (raw bytes, e.g. exported Drive file) is set.
type RPCResult struct {
	Result   json.RawMessage
	Data     []byte
	MimeType string
	Filename string
}

// RPCClient invokes registered Apps Script RPC methods on demand (v2 protocol),
// used by Drive, Docs, Slides, Calendar, and future services.
type RPCClient interface {
	Call(ctx context.Context, method string, params any, maxBytes int64) (*RPCResult, error)
	Mode() string
}

// ---------------------------------------------------------------------------
// Signed Web App client (supports both v1 attachments and v2 generic RPC)

const (
	FetchRequestLabel  = "school-email-sync attachment request v1"
	FetchResponseLabel = "school-email-sync attachment response v1"

	RPCRequestLabel  = "gws-mcp rpc request v2"
	RPCResponseLabel = "gws-mcp rpc response v2"

	// MaxRPCRequestBytes caps one v2 request (Apps Script refuses larger ones).
	MaxRPCRequestBytes = 8 << 20
)

// MarshalParams encodes RPC params without HTML escaping ("{}" for nil).
func MarshalParams(params any) ([]byte, error) {
	if params == nil {
		return []byte("{}"), nil
	}
	if raw, ok := params.(json.RawMessage); ok {
		return raw, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(params); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

type WebAppClient struct {
	url    string
	secret []byte
	client *http.Client
	now    func() time.Time
}

func NewWebAppClient(rawURL, secret string, timeout time.Duration, now func() time.Time) *WebAppClient {
	home, _ := url.Parse(rawURL)
	client := &http.Client{
		Timeout: timeout,
		// Apps Script answers a POST with a redirect to script.googleusercontent.com,
		// where the result is fetched with GET. A redirect anywhere else means the
		// deployment wants a signed-in Google user.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			h := req.URL.Hostname()
			if (req.URL.Scheme == "https" && (h == "script.google.com" || h == "script.googleusercontent.com")) ||
				(home != nil && req.URL.Host == home.Host) {
				return nil
			}
			return ErrWebAppSignIn
		},
	}
	return &WebAppClient{url: rawURL, secret: []byte(secret), client: client, now: now}
}

func (f *WebAppClient) Mode() string { return "Apps Script web app" }

func (f *WebAppClient) sign(parts ...string) string {
	m := hmac.New(sha256.New, f.secret)
	m.Write([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(m.Sum(nil))
}

type webAppAttachmentResp struct {
	OK       bool   `json:"ok"`
	Nonce    string `json:"nonce"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	Sig      string `json:"sig"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
	Filename string `json:"filename"`
	Error    struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (f *WebAppClient) postJSON(ctx context.Context, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, ErrWebAppSignIn):
			return nil, FetchError("the Apps Script web app asks for a Google sign-in, so this server cannot call it. Deploy it with \"Who has access: Anyone\"; " +
				"if your Workspace admin does not allow that, remove BRIDGE_WEBAPP_URL / ATTACHMENT_FETCH_URL from backend.env to fetch through the sync trigger instead (see README)")
		case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "Client.Timeout"):
			return nil, FetchError("Apps Script did not answer within %s; try again", f.client.Timeout)
		}
		return nil, fmt.Errorf("apps script web app: %w", err)
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || mt != "application/json" {
		resp.Body.Close()
		return nil, FetchError("the Apps Script web app answered HTTP %d (%s) instead of JSON. Check that BRIDGE_WEBAPP_URL / ATTACHMENT_FETCH_URL is the current "+
			"deployment's /exec URL and that the deployed version includes doPost (see apps-script/README.md)", resp.StatusCode, mt)
	}
	return resp, nil
}

// Fetch downloads one Gmail attachment via the v1 signed protocol.
func (f *WebAppClient) Fetch(ctx context.Context, messageID, partID string, maxBytes int64) ([]byte, error) {
	ts := strconv.FormatInt(f.now().UnixMilli(), 10)
	nonce := randomHex(16)
	limit := strconv.FormatInt(maxBytes, 10)
	body, _ := json.Marshal(map[string]any{
		"v": 1, "ts": json.Number(ts), "nonce": nonce, "messageId": messageID, "attachmentId": partID,
		"maxBytes": maxBytes, "sig": f.sign(FetchRequestLabel, ts, nonce, messageID, partID, limit),
	})
	resp, err := f.postJSON(ctx, body)
	if err != nil {
		// Preserve Gmail-specific timeout wording when called for Gmail attachments.
		var be Error
		if errors.As(err, &be) && strings.Contains(be.Msg, "did not answer within") {
			return nil, FetchError("Gmail did not deliver the attachment within %s; try again", f.client.Timeout)
		}
		return nil, err
	}
	defer resp.Body.Close()

	var r webAppAttachmentResp
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBytes/3*4+(1<<20))).Decode(&r); err != nil {
		return nil, fmt.Errorf("attachment web app: invalid response: %w", err)
	}
	if !r.OK {
		return nil, GmailAttachmentError(r.Error.Code, r.Error.Message)
	}
	sum := sha256.Sum256([]byte(r.Data))
	digest := hex.EncodeToString(sum[:])
	want := f.sign(FetchResponseLabel, nonce, strconv.FormatInt(r.Size, 10), digest)
	if r.Nonce != nonce || r.SHA256 != digest || !hmac.Equal([]byte(want), []byte(r.Sig)) {
		return nil, errors.New("attachment web app: response signature does not verify (wrong ATTACHMENT_FETCH_URL, or the file was altered)")
	}
	data, err := base64.StdEncoding.DecodeString(r.Data)
	r.Data = ""
	if err != nil || int64(len(data)) != r.Size {
		return nil, errors.New("attachment web app: response data is corrupt")
	}
	if int64(len(data)) > maxBytes {
		return nil, FetchError("the attachment is larger than the limit (ATTACHMENT_MAX_BYTES)")
	}
	return data, nil
}

type webAppRPCResp struct {
	OK       bool            `json:"ok"`
	Nonce    string          `json:"nonce"`
	Result   json.RawMessage `json:"result,omitempty"`
	Data     string          `json:"data,omitempty"`
	Size     int64           `json:"size,omitempty"`
	MimeType string          `json:"mimeType,omitempty"`
	Filename string          `json:"filename,omitempty"`
	SHA256   string          `json:"sha256"`
	Sig      string          `json:"sig"`
	Error    struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Call invokes a generic v2 RPC method on Apps Script (e.g. "drive.read_file",
// "docs.get_document", "slides.get_presentation").
func (f *WebAppClient) Call(ctx context.Context, method string, params any, maxBytes int64) (*RPCResult, error) {
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	paramsBytes, err := MarshalParams(params)
	if err != nil {
		return nil, err
	}
	// params travel as a JSON *string* and the signature covers exactly those
	// bytes: re-serializing parsed JSON in Apps Script would not reproduce Go's
	// encoding (escaping of <, >, &, U+2028, control characters, numbers).
	paramsHash := sha256Hex(paramsBytes)
	ts := strconv.FormatInt(f.now().UnixMilli(), 10)
	nonce := randomHex(16)
	limit := strconv.FormatInt(maxBytes, 10)
	sig := f.sign(RPCRequestLabel, ts, nonce, method, paramsHash, limit)

	body, err := json.Marshal(map[string]any{
		"v":        2,
		"ts":       json.Number(ts),
		"nonce":    nonce,
		"method":   method,
		"params":   string(paramsBytes),
		"maxBytes": maxBytes,
		"sig":      sig,
	})
	if err != nil {
		return nil, err
	}
	if len(body) > MaxRPCRequestBytes {
		return nil, FetchError("the request to Apps Script is too large (%d bytes, limit %d)", len(body), MaxRPCRequestBytes)
	}
	resp, err := f.postJSON(ctx, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var r webAppRPCResp
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBytes/3*4+(2<<20))).Decode(&r); err != nil {
		return nil, fmt.Errorf("rpc web app: invalid response: %w", err)
	}
	if !r.OK {
		return nil, GASError(r.Error.Code, r.Error.Message)
	}
	if r.Data != "" && len(r.Result) > 0 {
		return nil, errors.New("rpc web app: response carries both data and result")
	}
	payloadToHash := r.Data
	if payloadToHash == "" {
		payloadToHash = string(r.Result)
	}
	digest := sha256Hex([]byte(payloadToHash))
	want := f.sign(RPCResponseLabel, nonce, strconv.FormatInt(r.Size, 10), digest, r.MimeType, r.Filename)
	if r.Nonce != nonce || r.SHA256 != digest || !hmac.Equal([]byte(want), []byte(r.Sig)) {
		return nil, errors.New("rpc web app: response signature does not verify")
	}
	out := &RPCResult{Result: r.Result, MimeType: r.MimeType, Filename: r.Filename}
	if r.Data != "" {
		data, err := base64.StdEncoding.DecodeString(r.Data)
		if err != nil || (r.Size > 0 && int64(len(data)) != r.Size) {
			return nil, errors.New("rpc web app: response data is corrupt")
		}
		if int64(len(data)) > maxBytes {
			return nil, FetchError("the item is larger than the configured limit (ATTACHMENT_MAX_BYTES)")
		}
		out.Data = data
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Poll relays (when no Web App is deployed)

const (
	relayMaxPending = 8
	relayIdleTTL    = 90 * time.Second // keep an abandoned request for a retry
	relayReoffer    = 3 * time.Minute  // offer a claimed request again if nothing came back
)

// AttachmentRelayRequest is what Apps Script receives in attachmentRequests on poll.
type AttachmentRelayRequest struct {
	ID           string `json:"id"`
	MessageID    string `json:"messageId"`
	AttachmentID string `json:"attachmentId"`
	MaxBytes     int64  `json:"maxBytes"`
}

type attachmentRelayEntry struct {
	AttachmentRelayRequest
	claimed, idleSince time.Time
	waiters            int
	done               chan struct{}
	data               []byte
	err                error
}

func (q *attachmentRelayEntry) finished() bool {
	select {
	case <-q.done:
		return true
	default:
		return false
	}
}

// AttachmentRelay hands Gmail attachment requests to Apps Script on the next poll.
type AttachmentRelay struct {
	mu   sync.Mutex
	byID map[string]*attachmentRelayEntry
	now  func() time.Time
}

func NewAttachmentRelay(now func() time.Time) *AttachmentRelay {
	return &AttachmentRelay{byID: map[string]*attachmentRelayEntry{}, now: now}
}

func (r *AttachmentRelay) Mode() string {
	return "relay through the Apps Script sync (about once a minute)"
}

func (r *AttachmentRelay) expireLocked(now time.Time) {
	for id, q := range r.byID {
		if q.waiters == 0 && (q.finished() || now.Sub(q.idleSince) > relayIdleTTL) {
			delete(r.byID, id)
		}
	}
}

func (r *AttachmentRelay) Fetch(ctx context.Context, messageID, partID string, maxBytes int64) ([]byte, error) {
	r.mu.Lock()
	now := r.now()
	r.expireLocked(now)
	var q *attachmentRelayEntry
	for _, p := range r.byID {
		if p.MessageID == messageID && p.AttachmentID == partID && p.MaxBytes == maxBytes && !p.finished() {
			q = p // a retry joins the request that is already queued
			break
		}
	}
	if q == nil {
		if len(r.byID) >= relayMaxPending {
			r.mu.Unlock()
			return nil, FetchError("too many attachment requests are waiting for Apps Script; try again in a minute")
		}
		q = &attachmentRelayEntry{
			AttachmentRelayRequest: AttachmentRelayRequest{
				ID: "att_" + randomHex(8), MessageID: messageID, AttachmentID: partID, MaxBytes: maxBytes,
			},
			done: make(chan struct{}),
		}
		r.byID[q.ID] = q
	}
	q.waiters++
	r.mu.Unlock()

	select {
	case <-q.done:
		r.mu.Lock()
		defer r.mu.Unlock()
		q.waiters--
		data, err := q.data, q.err
		if q.waiters == 0 {
			q.data = nil
			delete(r.byID, q.ID)
		}
		return data, err
	case <-ctx.Done():
		r.mu.Lock()
		defer r.mu.Unlock()
		q.waiters--
		if q.waiters == 0 {
			q.idleSince = r.now()
		}
		if !q.claimed.IsZero() {
			return nil, FetchError("Apps Script is still downloading the attachment from Gmail. Call get_attachment again with the same arguments in a few seconds")
		}
		return nil, FetchError("the Gmail sync (Apps Script, runs about once a minute) has not picked up the request yet. " +
			"Call get_attachment again with the same arguments in about 30 seconds; if this keeps happening, check mailbox_status " +
			"(the sync must be running and Apps Script up to date)")
	}
}

func (r *AttachmentRelay) Claim(limit int) []AttachmentRelayRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.expireLocked(now)
	out := []AttachmentRelayRequest{}
	for _, q := range r.byID {
		if len(out) == limit {
			break
		}
		if q.finished() || (!q.claimed.IsZero() && now.Sub(q.claimed) < relayReoffer) {
			continue
		}
		q.claimed = now
		out = append(out, q.AttachmentRelayRequest)
	}
	return out
}

func (r *AttachmentRelay) Deliver(id string, data []byte, err error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	q := r.byID[id]
	if q == nil || q.finished() {
		return ErrNotFound
	}
	if q.waiters == 0 {
		delete(r.byID, id)
		return ErrRelayGone
	}
	q.data, q.err = data, err
	close(q.done)
	return nil
}

// ---------------------------------------------------------------------------
// Generic RPC Relay (v2 poll relay for Drive, Docs, Slides, ...)
//
// Requests wait in memory until Apps Script's next poll claims them. A claimed
// request is never offered again: Apps Script may already have performed it,
// and a write (creating a file, sending an invitation) must not run twice.
//
// Identical calls (same method and params) share one execution while it is
// pending or running, which is what makes "retry with the same arguments"
// safe after a timeout. For writes, a result that arrives after every caller
// gave up is kept for relayResultTTL so that the retry collects it. A read
// (see Fresh) result is kept only for freshResultTTL: long enough for the
// retry that follows a timeout, short enough not to serve stale data.

const (
	relayResultTTL     = 5 * time.Minute // keep an uncollected write result this long
	freshResultTTL     = time.Minute     // and an uncollected read result this long
	relayMaxKeptWrites = 32              // uncollected write results kept at most
	relayMaxKeptReads  = 16              // and uncollected read results (separate, so reads never evict writes)
	relayLostAfter     = 10 * time.Minute
	relayDefaultTimout = 40 * time.Second
)

type freshKey struct{}

// Fresh marks a call as a read: identical calls share it while pending, and
// a result nobody collected is reused only within freshResultTTL.
func Fresh(ctx context.Context) context.Context { return context.WithValue(ctx, freshKey{}, true) }

func isFresh(ctx context.Context) bool { v, _ := ctx.Value(freshKey{}).(bool); return v }

type RPCRelayRequest struct {
	ID       string          `json:"id"`
	Method   string          `json:"method"`
	Params   json.RawMessage `json:"params"`
	MaxBytes int64           `json:"maxBytes"`
}

type rpcRelayEntry struct {
	RPCRelayRequest
	key         string
	fresh       bool // reads: kept only briefly once delivered
	created     time.Time
	claimed     time.Time
	idleSince   time.Time
	deliveredAt time.Time
	waiters     int
	done        chan struct{}
	res         *RPCResult
	err         error
}

func (q *rpcRelayEntry) finished() bool {
	select {
	case <-q.done:
		return true
	default:
		return false
	}
}

type RPCRelay struct {
	mu   sync.Mutex
	byID map[string]*rpcRelayEntry
	now  func() time.Time
	// Timeout bounds one Call (default 40 s); retries collect the result later.
	Timeout time.Duration
}

func NewRPCRelay(now func() time.Time) *RPCRelay {
	return &RPCRelay{byID: map[string]*rpcRelayEntry{}, now: now, Timeout: relayDefaultTimout}
}

func (r *RPCRelay) Mode() string {
	return "relay through the Apps Script sync (about once a minute)"
}

func (r *RPCRelay) expireLocked(now time.Time) {
	var keptWrites, keptReads []*rpcRelayEntry
	for id, q := range r.byID {
		if q.waiters > 0 {
			continue
		}
		switch {
		case q.finished():
			ttl := relayResultTTL
			if q.fresh {
				ttl = freshResultTTL
			}
			if now.Sub(q.deliveredAt) > ttl {
				delete(r.byID, id)
			} else if q.fresh {
				keptReads = append(keptReads, q)
			} else {
				keptWrites = append(keptWrites, q)
			}
		case q.claimed.IsZero():
			if now.Sub(q.idleSince) > relayIdleTTL {
				delete(r.byID, id) // never picked up: dropping it is safe
			}
		default:
			// Claimed and unanswered: Apps Script may still deliver. Give up on
			// it eventually (the script died or could not report).
			if now.Sub(q.claimed) > relayLostAfter && now.Sub(q.idleSince) > relayResultTTL {
				delete(r.byID, id)
			}
		}
	}
	for _, k := range []struct {
		list []*rpcRelayEntry
		max  int
	}{{keptWrites, relayMaxKeptWrites}, {keptReads, relayMaxKeptReads}} {
		if len(k.list) <= k.max {
			continue
		}
		sort.Slice(k.list, func(i, j int) bool { return k.list[i].deliveredAt.Before(k.list[j].deliveredAt) })
		for _, q := range k.list[:len(k.list)-k.max] {
			delete(r.byID, q.ID)
		}
	}
}

func (r *RPCRelay) pendingLocked() int {
	n := 0
	for _, q := range r.byID {
		if !q.finished() {
			n++
		}
	}
	return n
}

func (r *RPCRelay) Call(ctx context.Context, method string, params any, maxBytes int64) (*RPCResult, error) {
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	paramsBytes, err := MarshalParams(params)
	if err != nil {
		return nil, err
	}
	if len(paramsBytes) > MaxRPCRequestBytes {
		return nil, FetchError("the request to Apps Script is too large (%d bytes, limit %d)", len(paramsBytes), MaxRPCRequestBytes)
	}
	fresh := isFresh(ctx)
	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	key := method + "\n" + string(paramsBytes) + "\n" + strconv.FormatInt(maxBytes, 10)

	r.mu.Lock()
	now := r.now()
	r.expireLocked(now)
	var q *rpcRelayEntry
	for _, p := range r.byID {
		if p.key == key && p.fresh == fresh {
			q = p // a retry joins the queued request or collects its kept result
			break
		}
	}
	if q == nil {
		if r.pendingLocked() >= relayMaxPending {
			r.mu.Unlock()
			return nil, FetchError("too many requests are waiting for Apps Script; try again in a minute")
		}
		q = &rpcRelayEntry{
			RPCRelayRequest: RPCRelayRequest{
				ID: "rpc_" + randomHex(8), Method: method, Params: json.RawMessage(paramsBytes), MaxBytes: maxBytes,
			},
			key:     key,
			fresh:   fresh,
			created: now,
			done:    make(chan struct{}),
		}
		r.byID[q.ID] = q
	}
	q.waiters++
	r.mu.Unlock()

	select {
	case <-q.done:
		r.mu.Lock()
		defer r.mu.Unlock()
		q.waiters--
		res, err := q.res, q.err
		if q.waiters == 0 {
			q.res = nil
			delete(r.byID, q.ID)
		}
		return res, err
	case <-ctx.Done():
		r.mu.Lock()
		defer r.mu.Unlock()
		q.waiters--
		if q.waiters == 0 {
			q.idleSince = r.now()
		}
		switch {
		case !q.claimed.IsZero() && !fresh && r.now().Sub(q.claimed) > relayReoffer:
			return nil, FetchError("Apps Script took %s %s ago and has not reported back: it may or may not have been applied. "+
				"Check the current state before trying again", method, r.now().Sub(q.claimed).Round(time.Minute))
		case !q.claimed.IsZero() && fresh:
			return nil, FetchError("Apps Script is still running %s. Try again with the same arguments in a few seconds", method)
		case !q.claimed.IsZero():
			return nil, FetchError("Apps Script is still running %s. Retry with exactly the same arguments within 5 minutes "+
				"to collect the result (the change is not made twice)", method)
		}
		return nil, FetchError("Apps Script (runs about once a minute) has not picked up %s yet. Retry with exactly the same arguments in about 30 seconds", method)
	}
}

// Claim hands up to limit queued requests to Apps Script. A claimed write is
// never offered again; a claimed read still awaited after relayReoffer is.
func (r *RPCRelay) Claim(limit int) []RPCRelayRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.expireLocked(now)
	var queued []*rpcRelayEntry
	for _, q := range r.byID {
		switch {
		case q.finished():
		case q.claimed.IsZero():
			queued = append(queued, q)
		case q.fresh && q.waiters > 0 && now.Sub(q.claimed) > relayReoffer:
			// A read Apps Script took but never answered (its run died or the
			// poll answer was lost): reading again is safe.
			queued = append(queued, q)
		}
	}
	sort.Slice(queued, func(i, j int) bool { return queued[i].created.Before(queued[j].created) })
	out := []RPCRelayRequest{}
	for _, q := range queued {
		if len(out) == limit {
			break
		}
		q.claimed = now
		out = append(out, q.RPCRelayRequest)
	}
	return out
}

// Deliver stores the result of a claimed request. A result that nobody waits
// for any more is kept (relayResultTTL for writes, freshResultTTL for reads)
// so that a retry with the same arguments collects it.
func (r *RPCRelay) Deliver(id string, res *RPCResult, err error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	q := r.byID[id]
	if q == nil || q.finished() {
		return ErrNotFound
	}
	q.res, q.err = res, err
	q.deliveredAt = r.now()
	close(q.done)
	return nil
}

func RelayMaxBody(maxBytes int64) int64 { return maxBytes/3*4 + (1 << 20) }

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

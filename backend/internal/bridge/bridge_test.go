package bridge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func signTest(secret string, parts ...string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(m.Sum(nil))
}

func TestWebAppRPCV2(t *testing.T) {
	secret := strings.Repeat("b", 40)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			V        int         `json:"v"`
			TS       json.Number `json:"ts"`
			Nonce    string      `json:"nonce"`
			Method   string      `json:"method"`
			Params   string      `json:"params"`
			MaxBytes json.Number `json:"maxBytes"`
			Sig      string      `json:"sig"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		pHash := sha256Hex([]byte(req.Params))
		if req.Method == "docs.get" && req.Params != `{"id":"doc1","note":"Q&A <b> \u2028"}` {
			t.Errorf("params sent as %q", req.Params)
		}
		want := signTest(secret, RPCRequestLabel, req.TS.String(), req.Nonce, req.Method, pHash, req.MaxBytes.String())
		if req.V != 2 || req.Sig != want {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": map[string]string{"code": "unauthorized", "message": "bad sig"}})
			return
		}
		switch req.Method {
		case "docs.get":
			resJSON := `{"title":"Lab Report","body":"Hello world"}`
			digest := sha256Hex([]byte(resJSON))
			sig := signTest(secret, RPCResponseLabel, req.Nonce, "0", digest, "", "")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "nonce": req.Nonce, "result": json.RawMessage(resJSON),
				"size": 0, "sha256": digest, "sig": sig,
			})
		case "drive.download", "drive.download.tampered":
			raw := []byte("pdf-bytes")
			b64 := base64.StdEncoding.EncodeToString(raw)
			digest := sha256Hex([]byte(b64))
			sig := signTest(secret, RPCResponseLabel, req.Nonce, strconv.Itoa(len(raw)), digest, "application/pdf", "syllabus.pdf")
			if req.Method == "drive.download.tampered" {
				sig = signTest(secret, RPCResponseLabel, req.Nonce, strconv.Itoa(len(raw)), digest, "application/pdf", "other.pdf")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "nonce": req.Nonce, "data": b64, "size": len(raw),
				"mimeType": "application/pdf", "filename": "syllabus.pdf", "sha256": digest, "sig": sig,
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": map[string]string{"code": "unknown_method", "message": req.Method}})
		}
	}))
	defer ts.Close()

	c := NewWebAppClient(ts.URL+"/exec", secret, 5*time.Second, time.Now)
	res, err := c.Call(context.Background(), "docs.get", map[string]string{"id": "doc1", "note": "Q&A <b> \u2028"}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.Result), "Lab Report") {
		t.Fatalf("unexpected result: %s", res.Result)
	}

	bin, err := c.Call(context.Background(), "drive.download", map[string]string{"id": "f1"}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if string(bin.Data) != "pdf-bytes" || bin.Filename != "syllabus.pdf" {
		t.Fatalf("unexpected binary result: %+v", bin)
	}

	if _, err := c.Call(context.Background(), "drive.download.tampered", nil, 1<<20); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("a changed filename must fail verification, got %v", err)
	}

	if _, err := c.Call(context.Background(), "slides.nope", nil, 1<<20); err == nil || !strings.Contains(err.Error(), "slides.nope") {
		t.Fatalf("expected unknown_method error, got %v", err)
	}
}

func TestRPCRelayRoundTrip(t *testing.T) {
	now := time.Now()
	relay := NewRPCRelay(func() time.Time { return now })

	done := make(chan *RPCResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := relay.Call(context.Background(), "drive.list", map[string]any{"q": "syllabus"}, 1<<20)
		if err != nil {
			errCh <- err
			return
		}
		done <- res
	}()

	var claimed []RPCRelayRequest
	for i := 0; i < 50; i++ {
		claimed = relay.Claim(3)
		if len(claimed) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(claimed) != 1 || claimed[0].Method != "drive.list" {
		t.Fatalf("claimed: %+v", claimed)
	}
	if err := relay.Deliver(claimed[0].ID, &RPCResult{Result: json.RawMessage(`{"files":[]}`)}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errCh:
		t.Fatal(err)
	case res := <-done:
		if string(res.Result) != `{"files":[]}` {
			t.Fatalf("got %s", res.Result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for relay result")
	}
}

func TestRPCRelayKeepsLateResultForRetry(t *testing.T) {
	now := time.Now()
	relay := NewRPCRelay(func() time.Time { return now })

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := relay.Call(ctx, "drive.create", map[string]any{"name": "x"}, 1<<20)
		errCh <- err
	}()
	var claimed []RPCRelayRequest
	for i := 0; i < 200 && len(claimed) == 0; i++ {
		claimed = relay.Claim(3)
		time.Sleep(2 * time.Millisecond)
	}
	if len(claimed) != 1 {
		t.Fatalf("claimed %d", len(claimed))
	}
	cancel() // the caller gives up while Apps Script is working
	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "within 5 minutes") {
		t.Fatalf("want still-executing error, got %v", err)
	}
	if got := relay.Claim(3); len(got) != 0 {
		t.Fatalf("abandoned request offered again: %+v", got)
	}
	if err := relay.Deliver(claimed[0].ID, &RPCResult{Result: json.RawMessage(`{"id":"f1"}`)}, nil); err != nil {
		t.Fatal(err)
	}
	// The retry collects the kept result without a new request.
	res, err := relay.Call(context.Background(), "drive.create", map[string]any{"name": "x"}, 1<<20)
	if err != nil || string(res.Result) != `{"id":"f1"}` {
		t.Fatalf("retry: %v %v", res, err)
	}
	if got := relay.Claim(3); len(got) != 0 {
		t.Fatalf("retry created a new request: %+v", got)
	}
	// Kept results expire.
	if err := relay.Deliver(claimed[0].ID, nil, nil); err != ErrNotFound {
		t.Fatalf("second delivery: %v", err)
	}
}

func claimOne(t *testing.T, relay *RPCRelay) RPCRelayRequest {
	t.Helper()
	for i := 0; i < 500; i++ {
		if got := relay.Claim(3); len(got) > 0 {
			return got[0]
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("nothing to claim")
	return RPCRelayRequest{}
}

func TestRPCRelayFreshReadsAreKeptBriefly(t *testing.T) {
	var mu sync.Mutex
	clock := time.Now()
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	advance := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }
	relay := NewRPCRelay(now)
	read := func(ctx context.Context) (*RPCResult, error) {
		return relay.Call(Fresh(ctx), "api.request", map[string]any{"get": "doc"}, 1<<20)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { _, err := read(ctx); errCh <- err }()
	req := claimOne(t, relay)
	cancel()
	if err := <-errCh; err == nil || strings.Contains(err.Error(), "within 5 minutes") {
		t.Fatalf("read timeout message: %v", err)
	}
	// Nobody waits: the late read result is kept briefly for the retry.
	if err := relay.Deliver(req.ID, &RPCResult{Result: json.RawMessage(`{"v":1}`)}, nil); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	advance(30 * time.Second)
	if res, err := read(context.Background()); err != nil || string(res.Result) != `{"v":1}` {
		t.Fatalf("retry within a minute: %v %v", res, err)
	}
	// Collected results are gone; a later identical read is a new request.
	done := make(chan *RPCResult, 1)
	go func() { res, _ := read(context.Background()); done <- res }()
	req2 := claimOne(t, relay)
	if req2.ID == req.ID {
		t.Fatal("read reused the old request")
	}
	_ = relay.Deliver(req2.ID, &RPCResult{Result: json.RawMessage(`{"v":2}`)}, nil)
	if res := <-done; string(res.Result) != `{"v":2}` {
		t.Fatalf("got %s", res.Result)
	}
	// An uncollected read result expires after a minute.
	ctx3, cancel3 := context.WithCancel(context.Background())
	go func() { _, err := read(ctx3); errCh <- err }()
	req3 := claimOne(t, relay)
	cancel3()
	<-errCh
	_ = relay.Deliver(req3.ID, &RPCResult{Result: json.RawMessage(`{"v":3}`)}, nil)
	advance(2 * time.Minute)
	go func() { res, _ := read(context.Background()); done <- res }()
	req4 := claimOne(t, relay)
	_ = relay.Deliver(req4.ID, &RPCResult{Result: json.RawMessage(`{"v":4}`)}, nil)
	if res := <-done; string(res.Result) != `{"v":4}` {
		t.Fatalf("stale read served: %s", res.Result)
	}
}

func TestRPCRelayBudgetsAndTimeout(t *testing.T) {
	relay := NewRPCRelay(time.Now)
	relay.Timeout = 30 * time.Millisecond
	// Fill the kept-results store: results of writes nobody waited for.
	for i := 0; i < relayMaxPending; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			_, err := relay.Call(ctx, "api.request", map[string]any{"n": i}, 1<<20)
			errCh <- err
		}()
		req := claimOne(t, relay)
		cancel()
		<-errCh
		if err := relay.Deliver(req.ID, &RPCResult{Result: json.RawMessage(`{}`)}, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Kept results do not block new work; the relay's own deadline ends the wait.
	start := time.Now()
	_, err := relay.Call(context.Background(), "api.request", map[string]any{"n": "new"}, 1<<20)
	if err == nil || !strings.Contains(err.Error(), "has not picked up") {
		t.Fatalf("want pickup timeout, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("relay timeout not applied")
	}
}

func TestRPCRelayReadsDoNotEvictWrites(t *testing.T) {
	relay := NewRPCRelay(time.Now)
	deliverAbandoned := func(ctx context.Context, n int) {
		cctx, cancel := context.WithCancel(ctx)
		errCh := make(chan error, 1)
		go func() {
			_, err := relay.Call(cctx, "api.request", map[string]any{"n": n}, 1<<20)
			errCh <- err
		}()
		req := claimOne(t, relay)
		cancel()
		<-errCh
		if err := relay.Deliver(req.ID, &RPCResult{Result: json.RawMessage(fmt.Sprintf(`{"n":%d}`, n))}, nil); err != nil {
			t.Fatal(err)
		}
	}
	deliverAbandoned(context.Background(), 0) // a write
	for i := 1; i <= relayMaxKeptReads+5; i++ {
		deliverAbandoned(Fresh(context.Background()), i) // many reads afterwards
	}
	res, err := relay.Call(context.Background(), "api.request", map[string]any{"n": 0}, 1<<20)
	if err != nil || string(res.Result) != `{"n":0}` {
		t.Fatalf("the write's result was evicted: %v %v", res, err)
	}
}

func TestRPCRelayReoffersLostReadsOnly(t *testing.T) {
	var mu sync.Mutex
	clock := time.Now()
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	relay := NewRPCRelay(now)
	relay.Timeout = 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _, _ = relay.Call(Fresh(ctx), "api.request", map[string]any{"get": 1}, 1<<20) }()
	go func() { _, _ = relay.Call(ctx, "api.request", map[string]any{"post": 1}, 1<<20) }()
	for i := 0; i < 500 && len(relay.byID) < 2; i++ {
		time.Sleep(2 * time.Millisecond)
	}
	if got := relay.Claim(5); len(got) != 2 {
		t.Fatalf("claimed %d", len(got))
	}
	mu.Lock()
	clock = clock.Add(relayReoffer + time.Second)
	mu.Unlock()
	got := relay.Claim(5)
	if len(got) != 1 || !strings.Contains(string(got[0].Params), "get") {
		t.Fatalf("re-offered %+v", got)
	}
}

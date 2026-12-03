// Package workspace holds what the REST-backed Google Workspace service modules
// (drive, docs, sheets, slides, calendar, tasks, contacts, forms) share: the
// bridged API client, tool registration with tiers and write gating, argument
// decoding, text paging and Drive helpers (search, comments).
package workspace

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/config"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/convert"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/server"
)

// Kit is embedded by service modules.
type Kit struct {
	API  *gapi.Client
	Cfg  config.Config
	Log  *slog.Logger
	Now  func() time.Time
	Conv *convert.Converter
}

// NewKit builds a Kit from the server's shared dependencies.
func NewKit(d server.Deps) Kit {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	return Kit{API: gapi.New(d.RPC, d.Cfg.AttachmentMaxBytes), Cfg: d.Cfg, Log: d.Log, Now: now, Conv: d.Converter}
}

// Tier groups tools like the Python google_workspace_mcp tool tiers: core
// tools are always listed; extended and complete ones only when TOOL_TIER
// allows them.
type Tier int

const (
	Core Tier = iota + 1
	Extended
	Complete
)

// ParseTier maps "core", "extended" and "complete" to a Tier.
func ParseTier(s string) (Tier, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "core":
		return Core, true
	case "extended":
		return Extended, true
	case "complete", "all", "":
		return Complete, true
	}
	return 0, false
}

// Kind says what a tool does to the user's data.
type Kind int

const (
	Read        Kind = iota // only reads
	Write                   // creates or changes something
	Destructive             // deletes, overwrites or shares something
)

// Tool describes one MCP tool of a service module.
type Tool struct {
	Name        string
	Title       string
	Description string
	Schema      string // JSON Schema of the arguments
	Tier        Tier
	Kind        Kind
	// Idempotent marks write tools that are safe to repeat.
	Idempotent bool
	Run        func(ctx context.Context, args json.RawMessage) (any, error)
}

// Register adds the tools the configuration allows: tools above TOOL_TIER are
// left out, and so are all non-read tools when MCP_ALLOW_WRITE=false.
func (k Kit) Register(reg *mcp.Registry, tools []Tool) {
	tier, _ := ParseTier(k.Cfg.ToolTier)
	for _, t := range tools {
		if t.Tier == 0 {
			t.Tier = Core
		}
		if t.Tier > tier || (t.Kind != Read && !k.Cfg.MCPAllowSend) {
			continue
		}
		ann := mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}
		switch t.Kind {
		case Write:
			ann = mcp.ToolAnnotations{OpenWorldHint: true, IdempotentHint: t.Idempotent}
		case Destructive:
			ann = mcp.ToolAnnotations{OpenWorldHint: true, DestructiveHint: true, IdempotentHint: t.Idempotent}
		}
		run := t.Run
		if t.Kind != Read && !t.Idempotent {
			run = guardRepeat(t.Name, run)
		}
		run = rejectUnknownArgs(t.Name, t.Schema, run)
		reg.AddTools(&mcp.Tool{
			Name:        t.Name,
			Title:       t.Title,
			Description: t.Description,
			InputSchema: mcp.MustSchema(t.Schema),
			Annotations: ann,
			Run:         run,
		})
	}
}

// A write tool that made several bridge calls and then ended without a known
// outcome (a timeout, a relay wait, a 5xx) may have applied part or all of its
// change. Its follow-up calls depend on what it read first, so an identical
// retry would read the changed state and could apply the change again (e.g.
// move the next rows, insert the text twice). The first identical retry within
// repeatGuardTTL is therefore refused with an explanation; calling once more
// runs it. Single-call writes are not guarded: the relay hands a retry the
// first call's result instead of running it again.
const repeatGuardTTL = 10 * time.Minute

var repeatGuard = struct {
	sync.Mutex
	until map[string]time.Time
}{until: map[string]time.Time{}}

func repeatKey(name string, raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if b, err := json.Marshal(v); err == nil { // canonical key order
			raw = b
		}
	}
	return name + "\n" + string(raw)
}

func guardRepeat(name string, run func(context.Context, json.RawMessage) (any, error)) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		key := repeatKey(name, raw)
		now := time.Now()
		repeatGuard.Lock()
		for k, t := range repeatGuard.until {
			if now.After(t) {
				delete(repeatGuard.until, k)
			}
		}
		_, blocked := repeatGuard.until[key]
		delete(repeatGuard.until, key)
		repeatGuard.Unlock()
		if blocked {
			return nil, mcp.UserErr("not repeated: the previous identical %s call ended without a known outcome after it had already sent "+
				"part of its work to Google, so running it again could apply the change twice. Check the current state first "+
				"(read the file, document, sheet or event). If the change is really missing, call %s again with the same arguments to run it.", name, name)
		}
		cctx, calls := gapi.WithCallCounter(ctx)
		out, err := run(cctx, raw)
		if err != nil && calls.N() >= 2 && gapi.Uncertain(err) {
			repeatGuard.Lock()
			if len(repeatGuard.until) < 1000 {
				repeatGuard.until[key] = now.Add(repeatGuardTTL)
			}
			repeatGuard.Unlock()
		}
		return out, err
	}
}

// Handler decodes the arguments into A and calls fn.
func Handler[A any](fn func(ctx context.Context, a A) (any, error)) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var a A
		if len(raw) > 0 && string(raw) != "null" {
			if err := mcp.DecodeArgs(raw, &a); err != nil {
				return nil, err
			}
		}
		return fn(ctx, a)
	}
}

// Clamp returns def when v is 0, else v limited to [lo, hi].
func Clamp(v, def, lo, hi int) int {
	if v == 0 {
		return def
	}
	return max(lo, min(hi, v))
}

// Page cuts text to maxChars characters starting at offset (in characters)
// and describes the cut in meta (text_chars, offset, truncated, next_offset).
func Page(text string, offset, maxChars int) (string, map[string]any, error) {
	if offset < 0 {
		return "", nil, mcp.UserErr("offset must not be negative")
	}
	n := utf8.RuneCountInString(text)
	meta := map[string]any{"text_chars": n}
	if offset == 0 && n <= maxChars {
		return text, meta, nil
	}
	if offset > 0 && offset >= n {
		return "", nil, mcp.UserErr("offset %d is past the end of the text (%d characters)", offset, n)
	}
	runes := []rune(text)
	end := min(n, offset+maxChars)
	meta["offset"] = offset
	if end < n {
		meta["truncated"], meta["next_offset"] = true, end
	}
	return string(runes[offset:end]), meta, nil
}

// TextResult returns a JSON metadata block followed by a text block, the shape
// tools use for long content.
func TextResult(meta any, text string) (mcp.ToolResult, error) {
	m, err := mcp.JSONText(meta)
	if err != nil {
		return mcp.ToolResult{}, err
	}
	content := []mcp.ToolContent{{Type: "text", Text: m}}
	if text != "" {
		content = append(content, mcp.ToolContent{Type: "text", Text: text})
	}
	return mcp.ToolResult{Content: content}, nil
}

// Need returns a user-facing error naming the first empty required argument.
func Need(pairs ...string) error {
	for i := 0; i+1 < len(pairs); i += 2 {
		if strings.TrimSpace(pairs[i+1]) == "" {
			return mcp.UserErr("%s is required", pairs[i])
		}
	}
	return nil
}

// OneOf checks that v is one of the allowed values.
func OneOf(name, v string, allowed ...string) error {
	for _, a := range allowed {
		if v == a {
			return nil
		}
	}
	return mcp.UserErr("%s must be one of %s (got %q)", name, strings.Join(allowed, ", "), v)
}

// StringList accepts a JSON array of strings or one comma-separated string.
type StringList []string

func (l *StringList) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*l = nil
		for _, part := range strings.Split(one, ",") {
			if p := strings.TrimSpace(part); p != "" {
				*l = append(*l, p)
			}
		}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return mcp.UserErr("expected a list of strings")
	}
	*l = many
	return nil
}

// JSONArg accepts a JSON value or a string holding JSON (some clients send
// nested arguments as strings).
type JSONArg json.RawMessage

func (j *JSONArg) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			*j = nil
			return nil
		}
		if !json.Valid([]byte(s)) {
			return mcp.UserErr("expected JSON, got a string that is not valid JSON")
		}
		*j = JSONArg(s)
		return nil
	}
	*j = append((*j)[:0], b...)
	return nil
}

// Decode unmarshals the value into v.
func (j JSONArg) Decode(v any) error {
	if len(j) == 0 {
		return nil
	}
	if err := json.Unmarshal(j, v); err != nil {
		return mcp.UserErr("invalid JSON argument: %v", err)
	}
	return nil
}

// Empty reports whether no value was given.
func (j JSONArg) Empty() bool { return len(j) == 0 || string(j) == "null" }

// rejectUnknownArgs refuses top-level arguments the tool's schema does not
// list when the schema says additionalProperties:false, so a misspelled
// argument is reported instead of silently ignored.
func rejectUnknownArgs(name, schema string, run func(context.Context, json.RawMessage) (any, error)) func(context.Context, json.RawMessage) (any, error) {
	var sc struct {
		Properties           map[string]json.RawMessage `json:"properties"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	if json.Unmarshal([]byte(schema), &sc) != nil || sc.AdditionalProperties == nil || *sc.AdditionalProperties {
		return run
	}
	known := make([]string, 0, len(sc.Properties))
	for k := range sc.Properties {
		known = append(known, k)
	}
	sort.Strings(known)
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var args map[string]json.RawMessage
		if len(raw) > 0 && json.Unmarshal(raw, &args) == nil {
			var bad []string
			for k := range args {
				if _, ok := sc.Properties[k]; !ok {
					bad = append(bad, k)
				}
			}
			if len(bad) > 0 {
				sort.Strings(bad)
				return nil, mcp.UserErr("%s does not take %s (its arguments: %s)", name, strings.Join(bad, ", "), strings.Join(known, ", "))
			}
		}
		return run(ctx, raw)
	}
}

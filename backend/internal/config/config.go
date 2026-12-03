// Package config loads runtime settings from the process environment.
package config

import (
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is read once from the environment at startup (systemd EnvironmentFile).
type Config struct {
	ListenAddr string
	DBPath     string

	// SyncSecret authenticates the Apps Script side (ingest, action polling, reporting).
	SyncSecret string
	// APISecret authenticates local clients (search, read, creating outbound actions).
	APISecret string
	// AllowRemoteAPI lets the client API be used through the Cloudflare tunnel.
	// Off by default: mutations and searches should only be requestable locally.
	AllowRemoteAPI bool

	ActionLease       time.Duration
	ActionMaxAttempts int
	LogLevel          slog.Level

	// EnabledServices lists the Google Workspace service modules to activate
	// (e.g. ["gmail"], or ["gmail", "drive", "docs"]). Empty means all of them
	// (ENABLED_SERVICES unset or "all").
	EnabledServices []string

	// MCPListenAddr is the loopback address of the MCP endpoint, reached only
	// through the OpenAI Secure MCP Tunnel or local MCP clients (never routed
	// by Cloudflare). Empty disables it.
	MCPListenAddr string
	// MCPServerName overrides serverInfo.name in MCP initialize responses.
	MCPServerName string
	// MCPServerTitle overrides serverInfo.title in MCP initialize responses.
	MCPServerTitle string
	// MCPSendDelay holds high-impact actions (like sending email) queued through
	// MCP before Apps Script may execute them, giving a cancel window ("undo").
	MCPSendDelay time.Duration
	// MCPAllowSend exposes write/mutation tools (also configurable via MCP_ALLOW_WRITE).
	// When false, MCP is read-only.
	MCPAllowSend bool
	// ToolTier limits the MCP tools listed for the REST-backed Workspace
	// services: "core", "extended" or "complete" (default, everything).
	ToolTier string

	// BridgeWebAppURL (env BRIDGE_WEBAPP_URL or legacy ATTACHMENT_FETCH_URL) is the
	// Apps Script web app (/exec URL) used for on-demand RPC and file fetches.
	// Requests are signed with BridgeWebAppSecret. When empty, on-demand requests
	// ride on the Apps Script action poll (relay mode) instead.
	BridgeWebAppURL    string
	BridgeWebAppSecret string

	// AttachmentMaxBytes is the largest attachment/file downloaded and converted.
	AttachmentMaxBytes int64
	// AttachmentFetchTimeout bounds on-demand downloads/RPC from Apps Script;
	// AttachmentConvertTimeout bounds text extraction and image conversion.
	AttachmentFetchTimeout   time.Duration
	AttachmentConvertTimeout time.Duration
}

const MinSecretLen = 32

// Load reads and validates Config using getenv.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		ListenAddr:        "127.0.0.1:8766",
		ActionLease:       10 * time.Minute,
		ActionMaxAttempts: 5,
		LogLevel:          slog.LevelInfo,

		MCPListenAddr:  "127.0.0.1:8767",
		MCPServerName:  "gws-mcp",
		MCPServerTitle: "Google Workspace (Zero-Auth)",
		MCPSendDelay:   60 * time.Second,
		MCPAllowSend:   true,
		ToolTier:       "complete",

		AttachmentMaxBytes:       10 << 20,
		AttachmentFetchTimeout:   40 * time.Second,
		AttachmentConvertTimeout: 15 * time.Second,
	}
	if v := strings.TrimSpace(getenv("LISTEN_ADDR")); v != "" {
		c.ListenAddr = v
	}
	if err := RequireLoopback(c.ListenAddr); err != nil {
		return c, err
	}

	c.DBPath = DefaultDBPath(getenv, false)
	if strings.ContainsAny(c.DBPath, "?#") {
		return c, errors.New("DB_PATH must not contain '?' or '#'")
	}

	c.SyncSecret = strings.TrimSpace(getenv("SYNC_SECRET"))
	c.APISecret = strings.TrimSpace(getenv("API_SECRET"))
	if len(c.SyncSecret) < MinSecretLen {
		return c, fmt.Errorf("SYNC_SECRET must be set and at least %d characters (generate one with: gws-mcp gen-secret)", MinSecretLen)
	}
	if len(c.APISecret) < MinSecretLen {
		return c, fmt.Errorf("API_SECRET must be set and at least %d characters (generate one with: gws-mcp gen-secret)", MinSecretLen)
	}
	if c.SyncSecret == c.APISecret {
		return c, errors.New("SYNC_SECRET and API_SECRET must be different")
	}

	if v := strings.TrimSpace(getenv("ENABLED_SERVICES")); v != "" {
		var svcs []string
		seen := map[string]bool{}
		for _, part := range strings.Split(v, ",") {
			name := strings.ToLower(strings.TrimSpace(part))
			if name == "" || seen[name] {
				continue
			}
			if name == "all" {
				svcs, seen = nil, map[string]bool{"all": true}
				break
			}
			seen[name] = true
			svcs = append(svcs, name)
		}
		if len(svcs) == 0 && !seen["all"] {
			return c, errors.New("ENABLED_SERVICES must list at least one service (e.g. gmail) or be \"all\"")
		}
		c.EnabledServices = svcs
	}

	if v := strings.TrimSpace(getenv("ALLOW_REMOTE_CLIENT_API")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return c, fmt.Errorf("ALLOW_REMOTE_CLIENT_API: %w", err)
		}
		c.AllowRemoteAPI = b
	}
	if v := strings.TrimSpace(getenv("ACTION_LEASE_SECONDS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 60 || n > 3600 {
			return c, errors.New("ACTION_LEASE_SECONDS must be an integer between 60 and 3600")
		}
		c.ActionLease = time.Duration(n) * time.Second
	}
	if v := strings.TrimSpace(getenv("ACTION_MAX_ATTEMPTS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 20 {
			return c, errors.New("ACTION_MAX_ATTEMPTS must be an integer between 1 and 20")
		}
		c.ActionMaxAttempts = n
	}
	if v := strings.TrimSpace(getenv("LOG_LEVEL")); v != "" {
		if err := c.LogLevel.UnmarshalText([]byte(v)); err != nil {
			return c, fmt.Errorf("LOG_LEVEL: %w", err)
		}
	}

	if v := strings.TrimSpace(getenv("MCP_LISTEN_ADDR")); v != "" {
		c.MCPListenAddr = v
		if strings.EqualFold(v, "off") {
			c.MCPListenAddr = ""
		}
	}
	if v := strings.TrimSpace(getenv("MCP_SERVER_NAME")); v != "" {
		c.MCPServerName = v
	}
	if v := strings.TrimSpace(getenv("MCP_SERVER_TITLE")); v != "" {
		c.MCPServerTitle = v
	}
	if c.MCPListenAddr != "" {
		if err := RequireLoopback(c.MCPListenAddr); err != nil {
			return c, fmt.Errorf("MCP_LISTEN_ADDR: %w", err)
		}
		if c.MCPListenAddr == c.ListenAddr {
			return c, errors.New("MCP_LISTEN_ADDR must differ from LISTEN_ADDR (only LISTEN_ADDR is published through Cloudflare)")
		}
	}
	if v := strings.TrimSpace(getenv("MCP_SEND_DELAY_SECONDS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 900 {
			return c, errors.New("MCP_SEND_DELAY_SECONDS must be an integer between 0 and 900")
		}
		c.MCPSendDelay = time.Duration(n) * time.Second
	}
	// Support both MCP_ALLOW_WRITE (general) and legacy MCP_ALLOW_SEND.
	if v := firstNonEmpty(getenv("MCP_ALLOW_WRITE"), getenv("MCP_ALLOW_SEND")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return c, fmt.Errorf("MCP_ALLOW_WRITE/MCP_ALLOW_SEND: %w", err)
		}
		c.MCPAllowSend = b
	}

	if v := strings.ToLower(strings.TrimSpace(getenv("TOOL_TIER"))); v != "" {
		if v != "core" && v != "extended" && v != "complete" {
			return c, errors.New("TOOL_TIER must be core, extended or complete")
		}
		c.ToolTier = v
	}

	// Support both BRIDGE_WEBAPP_URL/SECRET and legacy ATTACHMENT_FETCH_URL/SECRET.
	webAppURL := firstNonEmpty(getenv("BRIDGE_WEBAPP_URL"), getenv("ATTACHMENT_FETCH_URL"))
	if webAppURL != "" {
		if err := CheckWebAppURL(webAppURL); err != nil {
			return c, err
		}
		c.BridgeWebAppURL = webAppURL
		c.BridgeWebAppSecret = firstNonEmpty(getenv("BRIDGE_WEBAPP_SECRET"), getenv("ATTACHMENT_FETCH_SECRET"))
		if len(c.BridgeWebAppSecret) < MinSecretLen {
			return c, fmt.Errorf("BRIDGE_WEBAPP_SECRET (or ATTACHMENT_FETCH_SECRET) must be set and at least %d characters when BRIDGE_WEBAPP_URL/ATTACHMENT_FETCH_URL is set", MinSecretLen)
		}
		if c.BridgeWebAppSecret == c.SyncSecret || c.BridgeWebAppSecret == c.APISecret {
			return c, errors.New("BRIDGE_WEBAPP_SECRET / ATTACHMENT_FETCH_SECRET must differ from SYNC_SECRET and API_SECRET")
		}
	}
	if v := strings.TrimSpace(getenv("ATTACHMENT_MAX_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1<<10 || n > 25<<20 {
			return c, errors.New("ATTACHMENT_MAX_BYTES must be an integer between 1024 and 26214400 (25 MiB, Gmail's limit)")
		}
		c.AttachmentMaxBytes = n
	}
	for name, dst := range map[string]*time.Duration{
		"ATTACHMENT_FETCH_TIMEOUT_SECONDS":   &c.AttachmentFetchTimeout,
		"ATTACHMENT_CONVERT_TIMEOUT_SECONDS": &c.AttachmentConvertTimeout,
	} {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 5 || n > 300 {
				return c, fmt.Errorf("%s must be an integer between 5 and 300", name)
			}
			*dst = time.Duration(n) * time.Second
		}
	}
	return c, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// CheckWebAppURL accepts an Apps Script web app URL (https://script.google.com/.../exec)
// or, for tests, plain HTTP on loopback.
func CheckWebAppURL(v string) error {
	u, err := url.Parse(v)
	switch {
	case err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "":
	case u.Scheme == "https" && u.Host == "script.google.com" && strings.HasSuffix(u.Path, "/exec"):
		return nil
	case u.Scheme == "http" && IsLoopbackHost(u.Host):
		return nil
	}
	return errors.New("BRIDGE_WEBAPP_URL / ATTACHMENT_FETCH_URL must be the web app URL https://script.google.com/macros/s/<id>/exec (Deploy -> Manage deployments in Apps Script)")
}

// DefaultDBPath resolves DB_PATH, then systemd's $STATE_DIRECTORY (preferring an
// existing workspace.db or legacy mail.db), then (for backup run from a shell)
// the service's state directory (gws-mcp or legacy school-email-sync), then ./data.
func DefaultDBPath(getenv func(string) string, preferServiceDir bool) string {
	if v := strings.TrimSpace(getenv("DB_PATH")); v != "" {
		return v
	}
	if sd := getenv("STATE_DIRECTORY"); sd != "" {
		dir := strings.Split(sd, ":")[0]
		ws := filepath.Join(dir, "workspace.db")
		if _, err := os.Stat(ws); err == nil {
			return ws
		}
		legacy := filepath.Join(dir, "mail.db")
		if _, err := os.Stat(legacy); err == nil {
			return legacy
		}
		return ws
	}
	if preferServiceDir {
		if home, err := os.UserHomeDir(); err == nil {
			candidates := []string{
				filepath.Join(home, ".local", "state", "gws-mcp", "workspace.db"),
				filepath.Join(home, ".local", "state", "gws-mcp", "mail.db"),
				filepath.Join(home, ".local", "state", "school-email-sync", "mail.db"),
			}
			for _, p := range candidates {
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
	}
	return filepath.Join("data", "workspace.db")
}

// IsLoopbackHost reports whether host (with optional :port) is localhost or a loopback IP.
func IsLoopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// RequireLoopback refuses to listen anywhere but a loopback IP. Public access goes
// through cloudflared, which connects to the backend over loopback.
func RequireLoopback(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("LISTEN_ADDR %q: %w", addr, err)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("LISTEN_ADDR %q: invalid port", addr)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("LISTEN_ADDR %q: must be a loopback IP such as 127.0.0.1 (the backend is never exposed directly)", addr)
	}
	return nil
}

// NewLogger writes logfmt lines to stderr without timestamps; journald adds those.
func NewLogger(level slog.Level) *slog.Logger {
	return NewLoggerTo(os.Stderr, level)
}

// NewLoggerTo writes logfmt lines to w without timestamps.
func NewLoggerTo(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
}

// NewStdLogger routes net/http's internal error log (TLS noise, bad requests) to slog.
func NewStdLogger(l *slog.Logger) *log.Logger {
	return slog.NewLogLogger(l.Handler(), slog.LevelWarn)
}

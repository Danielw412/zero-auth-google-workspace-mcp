// Command gws-mcp is the Linux backend for Zero-Auth Google Workspace MCP.
//
// It bridges Google Workspace services (Gmail today; extensible to Drive, Docs,
// Slides, Calendar, etc.) via Google Apps Script without storing Google OAuth
// credentials on the server. It listens on loopback only; Cloudflare Tunnel and
// OpenAI Secure MCP Tunnel (or local MCP clients) connect over loopback.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/config"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/server"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/services/calendar"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/services/contacts"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/services/docs"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/services/drive"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/services/forms"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/services/gmail"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/services/sheets"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/services/slides"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/services/tasks"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/store"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

const usageText = `usage: gws-mcp <command>

commands:
  serve              run the HTTP + MCP backend (configuration comes from the environment)
  backup [-db PATH] DEST
                     write a consistent snapshot of the database to DEST (safe while serving)
  gen-secret         print a new random 256-bit secret (hex)
  tools              list the MCP tools of the enabled services as Markdown
                     (honours ENABLED_SERVICES, TOOL_TIER and MCP_ALLOW_WRITE)
  version            print the version
`

// serviceOrder lists every available service in registration order (the
// order of tools in tools/list); ENABLED_SERVICES unset or "all" enables all.
var serviceOrder = []string{"gmail", "drive", "docs", "sheets", "slides", "forms", "calendar", "tasks", "contacts"}

// serviceFactories maps ENABLED_SERVICES names to their constructors.
// Add new Google Workspace services here and to serviceOrder.
var serviceFactories = map[string]func(server.Deps) server.Service{
	"calendar": func(d server.Deps) server.Service { return calendar.New(d) },
	"contacts": func(d server.Deps) server.Service { return contacts.New(d) },
	"docs":     func(d server.Deps) server.Service { return docs.New(d) },
	"drive":    func(d server.Deps) server.Service { return drive.New(d) },
	"forms":    func(d server.Deps) server.Service { return forms.New(d) },
	"gmail":    func(d server.Deps) server.Service { return gmail.New(d) },
	"sheets":   func(d server.Deps) server.Service { return sheets.New(d) },
	"slides":   func(d server.Deps) server.Service { return slides.New(d) },
	"tasks":    func(d server.Deps) server.Service { return tasks.New(d) },
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usageText)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = cmdServe()
	case "backup":
		err = cmdBackup(os.Args[2:])
	case "gen-secret":
		err = cmdGenSecret()
	case "tools":
		err = cmdTools()
	case "version", "-v", "--version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Print(usageText)
	default:
		fmt.Fprint(os.Stderr, usageText)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func cmdServe() error {
	// The database, its WAL and any temp files must not be readable by other users.
	syscall.Umask(0o077)

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	logger := config.NewLogger(cfg.LogLevel)

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	srv := server.New(cfg, st, logger, time.Now, version)
	initCtx := context.Background()
	enabled := cfg.EnabledServices
	if len(enabled) == 0 {
		for _, name := range serviceOrder {
			if serviceFactories[name] != nil {
				enabled = append(enabled, name)
			}
		}
	}
	for _, name := range enabled {
		factory, ok := serviceFactories[name]
		if !ok {
			var known []string
			for _, k := range serviceOrder {
				if serviceFactories[k] != nil {
					known = append(known, k)
				}
			}
			return fmt.Errorf("ENABLED_SERVICES: unknown service %q (available: %s, or all)", name, strings.Join(known, ", "))
		}
		if err := srv.Register(initCtx, factory(srv.Deps())); err != nil {
			return err
		}
	}

	httpSrv := newHTTPServer(srv.Routes(), logger, 60*time.Second)

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return err
	}
	logger.Info("listening", "addr", ln.Addr().String(), "db", cfg.DBPath, "services", strings.Join(srv.ServiceNames(), ","), "version", version)
	servers := []*http.Server{httpSrv}
	listeners := []net.Listener{ln}

	// The MCP endpoint gets its own loopback port: only LISTEN_ADDR is routed by
	// Cloudflare, so MCP tools are reachable solely via loopback / Secure MCP Tunnel.
	if cfg.MCPListenAddr != "" {
		mcpLn, err := net.Listen("tcp", cfg.MCPListenAddr)
		if err != nil {
			ln.Close()
			return fmt.Errorf("MCP_LISTEN_ADDR: %w", err)
		}
		mcpWrite := max(60*time.Second, cfg.AttachmentFetchTimeout+cfg.AttachmentConvertTimeout+15*time.Second)
		servers = append(servers, newHTTPServer(srv.MCPRoutes(), logger, mcpWrite))
		listeners = append(listeners, mcpLn)
		logger.Info("mcp listening", "addr", mcpLn.Addr().String(), "write_enabled", cfg.MCPAllowSend,
			"send_delay_s", int(cfg.MCPSendDelay.Seconds()), "bridge", srv.BridgeMode(),
			"attachment_max_bytes", cfg.AttachmentMaxBytes)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, len(servers))
	for i := range servers {
		go func(s *http.Server, l net.Listener) { errCh <- s.Serve(l) }(servers[i], listeners[i])
	}

	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = err
		}
	}
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, s := range servers {
		if err := s.Shutdown(shutdownCtx); err != nil && serveErr == nil {
			serveErr = err
		}
	}
	return serveErr
}

func newHTTPServer(h http.Handler, logger *slog.Logger, writeTimeout time.Duration) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    32 << 10,
		ErrorLog:          config.NewStdLogger(logger),
	}
}

func cmdBackup(args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	dbPath := fs.String("db", "", "database path (default: DB_PATH, then $STATE_DIRECTORY/workspace.db, then ~/.local/state/gws-mcp/workspace.db)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: gws-mcp backup [-db PATH] DEST")
	}
	path := *dbPath
	if path == "" {
		path = config.DefaultDBPath(os.Getenv, true)
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("database not found: %w", err)
	}
	syscall.Umask(0o077)
	st, err := store.Open(path)
	if err != nil {
		return err
	}
	defer st.Close()
	dest := fs.Arg(0)
	if err := st.Backup(context.Background(), dest); err != nil {
		return err
	}
	fmt.Println("backup written to", dest)
	return nil
}

func cmdGenSecret() error {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	fmt.Println(hex.EncodeToString(b))
	return nil
}

// cmdTools prints the MCP tools each enabled service registers, without
// opening the database or needing secrets.
func cmdTools() error {
	getenv := func(k string) string {
		switch k {
		case "SYNC_SECRET":
			return strings.Repeat("s", config.MinSecretLen)
		case "API_SECRET":
			return strings.Repeat("a", config.MinSecretLen)
		case "BRIDGE_WEBAPP_URL", "ATTACHMENT_FETCH_URL", "LISTEN_ADDR", "MCP_LISTEN_ADDR", "DB_PATH":
			return ""
		}
		return os.Getenv(k)
	}
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	logger := config.NewLogger(slog.LevelError)
	srv := server.New(cfg, nil, logger, time.Now, version)
	names := cfg.EnabledServices
	if len(names) == 0 {
		names = serviceOrder
	}
	total := 0
	for _, name := range names {
		factory, ok := serviceFactories[name]
		if !ok {
			return fmt.Errorf("ENABLED_SERVICES: unknown service %q (available: %s, or all)", name, strings.Join(serviceOrder, ", "))
		}
		reg := mcp.NewRegistry()
		factory(srv.Deps()).RegisterMCP(reg)
		tools := reg.Tools()
		fmt.Printf("### %s (%d tools)\n\n| Tool | Kind | Description |\n| --- | --- | --- |\n", name, len(tools))
		for _, t := range tools {
			kind := "write"
			switch {
			case t.Annotations.ReadOnlyHint:
				kind = "read"
			case t.Annotations.DestructiveHint:
				kind = "write (destructive)"
			}
			fmt.Printf("| `%s` | %s | %s |\n", t.Name, kind, firstSentence(t.Description))
		}
		fmt.Println()
		total += len(tools)
	}
	fmt.Printf("%d tools in total.\n", total)
	return nil
}

func firstSentence(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '.' && s[i+1] == ' ' {
			s = s[:i+1]
			break
		}
	}
	return strings.ReplaceAll(s, "|", "\\|")
}

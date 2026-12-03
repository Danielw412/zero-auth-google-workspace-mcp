# Zero-Auth Google Workspace MCP (`gws-mcp`)

A self-hosted, **zero-OAuth** Model Context Protocol (MCP) server for Google
Workspace — designed for personal and restricted school/enterprise Google
accounts where creating Google Cloud OAuth apps is blocked or inconvenient.

Instead of storing Google OAuth tokens or GCP credentials on your server, a
small **Google Apps Script** project runs inside your Google account and does
every Google call with your own authorization; a single lightweight Go binary
(`gws-mcp`) on your Linux server serves the MCP tools.

| Service | What the tools do |
| --- | --- |
| **Gmail** | Full-text search over a synced local copy, threads, attachments (PDF/Word/image to text), send/reply/forward with a cancel window, scheduled send, drafts, labels, archive/trash, filters, label management, vacation responder |
| **Drive** | Search, list folders and shared drives, read any file as text (Docs as Markdown, PDFs, Word, images), upload, import to Docs/Sheets/Slides, copy, move, rename, trash, sharing and permissions |
| **Docs** | Read as text or Markdown, structure and tables with indices, create, insert/format text, find & replace, tables, images, headers/footers, tabs, PDF export, comments |
| **Sheets** | Read/write ranges, formulas, notes, formatting, conditional formatting, tabs, tables, named ranges, row/column sizing, comments |
| **Slides** | Deck digest, slide text and element markup, render slides to images, batch updates, comments |
| **Forms** | Create forms, add/edit/move questions, quiz settings, publish settings, read responses |
| **Calendar** | Calendars, events (all-day, recurring, Meet, attendees, RSVP), free/busy, out of office, focus time, sharing |
| **Tasks** | Task lists and tasks with subtasks, due dates, moves |
| **Contacts** | Search contacts, "other contacts" and the Workspace directory; create, update and group contacts |

That is 110 MCP tools. Run `gws-mcp tools` to list them with the current
settings ([docs/tools.md](docs/tools.md) has the full list); `TOOL_TIER=core`
keeps the 50 essential ones and `extended` 80.

```
 Google Workspace ──▶ Google Apps Script ──HTTPS──▶ Cloudflare edge ──Tunnel──▶ cloudflared ──▶ gws-mcp :8766 ──▶ SQLite
 (Gmail, Drive, Docs, (Core.gs, Gmail.gs,            (TLS, public               (outbound-only   (sync & bridge)   ~/.local/state/
  Sheets, Slides,      Workspace.gs, Forms.gs:       hostname)                  connection)            │          gws-mcp/workspace.db
  Calendar, ...)       1-min trigger + Web App)                                                  same process
 AI Clients / ChatGPT ──▶ OpenAI Secure MCP Tunnel (or local MCP client) ──────────────────────▶ gws-mcp :8767
                          (tunnel-client, outbound-only)                                          (MCP endpoint)
```

* **Zero Google credentials on the server:** Apps Script (`apps-script/`) is
  the only component that touches Google. For Drive, Docs, Sheets, Slides,
  Calendar, Tasks and Contacts the backend sends a signed description of a
  REST call; `Workspace.gs` performs it with `ScriptApp.getOAuthToken()` against
  an allowlist of Google API hosts and returns the answer. Gmail is synced into
  SQLite for instant full-text search.
* **Modular Go backend (`backend/`):** one Go binary (`gws-mcp`, loopback
  only, one external dependency: `mattn/go-sqlite3`). Core packages handle
  SQLite, the outbound action queue, HMAC-signed web app / poll-relay RPC,
  sandboxed in-memory file conversion (`poppler-utils` + `bwrap`), HTTP auth,
  and MCP Streamable HTTP; each Google product is a service package.
* **Safety:** `MCP_ALLOW_WRITE=false` hides every tool that changes data,
  `TOOL_TIER` trims the tool list, sending mail has a cancel window, and all
  retrieved content is marked as untrusted data for the model.
* **Tiny footprint:** only `gws-mcp` (systemd user service), `cloudflared`, and
  optionally `tunnel-client` (for ChatGPT). No Docker, Node, Chromium, Redis, or
  external database server.

### Not available

These parts of the Python `google_workspace_mcp` server need things a
zero-OAuth Apps Script bridge cannot provide:

* **Google Chat**: the Chat API only works for a configured Chat app in a
  standard Google Cloud project.
* **Apps Script project management** (`get_script_project`, deployments, ...):
  the Apps Script API must be enabled in a standard Cloud project and in the
  user's Apps Script settings.
* **Programmable Search** (`search_custom`): needs a Cloud API key and a search
  engine ID.
* **Drive upload sessions** (`return_upload_url`) and reading local server
  files (`file_path`): uploads go through Apps Script instead, about 6 MB when
  the content is sent inline and up to 49 MB from a public https URL.

---

## Project layout

```
apps-script/
  appsscript.json           Manifest (advanced services that enable the REST APIs, OAuth scopes)
  Core.gs                   Shared bridge runtime (syncTick, action journal, signed v1/v2 RPC, relay)
  Gmail.gs                  Gmail module (sync, drafts, actions, attachments)
  Workspace.gs              Google REST bridge ("api.request") for Drive/Docs/Sheets/Slides/Calendar/Tasks/People/Gmail settings
  Forms.gs                  Google Forms on FormApp
  README.md                 Apps Script installation & Web App setup
backend/
  cmd/gws-mcp/              CLI entrypoint (serve, tools, backup, gen-secret, version)
  internal/
    config/                 Environment configuration & legacy env/path fallbacks
    store/                  SQLite pool, core migrations, per-service migrations, action queue
    bridge/                 Apps Script on-demand transport (signed Web App + poll relay, v1 & v2 RPC)
    gapi/                   Google REST client over the bridge (+ gapitest fake for tests)
    workspace/              Shared kit for REST services: tool tiers & write gating, paging, Drive helpers, comments
    convert/                In-memory file conversion (PDF via bwrap+poppler, DOCX, text/CSV, images)
    mcp/                    Stateless Streamable HTTP MCP server, tool/resource/instructions registry
    server/                 Core HTTP host, auth/Cloudflare guards, Service & ActionHandler interfaces
    services/
      gmail/                Gmail (SQLite FTS5 sync, MCP tools, attachments, filters/labels/vacation)
      drive/ docs/ sheets/ slides/ forms/ calendar/ tasks/ contacts/
docs/
  adding-a-service.md       Developer guide for adding another Google service
  tools.md                  Every MCP tool (generated with `gws-mcp tools`)
deploy/
  gws-mcp.service           systemd user unit for the backend
  gws-mcp-chatgpt.service   systemd user unit for OpenAI Secure MCP Tunnel
  cloudflared.service       systemd unit for Cloudflare Tunnel
  install-backend.sh        Build/install/restart gws-mcp (auto-migrates legacy school-email-sync)
  install-chatgpt-tunnel.sh Configure tunnel-client and start gws-mcp-chatgpt.service
  install-cloudflared.sh    Install cloudflared and connect the tunnel (sudo)
  smoke-test.sh             Non-destructive checks of a running deployment
  backup.sh                 Consistent compressed DB snapshot with rotation
tests/apps-script/          Runs apps-script/*.gs under Node: unit tests with fake Google APIs, and
                            end-to-end tests against a real gws-mcp binary
.env.example                Backend environment variables reference
Makefile                    build / test / install
```

Runtime files outside the repository (never committed):

| Path | Contents | Mode |
| --- | --- | --- |
| `~/.config/gws-mcp/backend.env` | `SYNC_SECRET`, `API_SECRET`, `LISTEN_ADDR`, `ENABLED_SERVICES`, optional `BRIDGE_WEBAPP_URL` / `BRIDGE_WEBAPP_SECRET` | 0600 |
| `~/.local/state/gws-mcp/workspace.db` (+ `-wal`, `-shm`) | SQLite database | 0600, dir 0700 |
| `~/.local/bin/gws-mcp` | Installed binary | 0755 |
| `~/.config/systemd/user/gws-mcp.service` | Backend user service | |
| `/etc/cloudflared/school-email-sync.env` | `TUNNEL_TOKEN` | root 0600 |
| `/etc/systemd/system/cloudflared.service` | Cloudflare tunnel unit | |
| `~/.config/gws-mcp/chatgpt-tunnel.env` | `CONTROL_PLANE_API_KEY` (OpenAI runtime key) | 0600 |
| `~/.config/tunnel-client/gws-mcp.yaml` | `tunnel-client` profile | 0600 |
| `~/.config/systemd/user/gws-mcp-chatgpt.service` | ChatGPT tunnel user service | |

---

## Setup

Requirements on the Linux server: `golang-go` (1.22+), `gcc` (cgo for SQLite),
`curl`, and user lingering (`loginctl enable-linger $USER`). For reading PDF
attachments/files: `poppler-utils` and `bubblewrap`. Node 18+ is only needed to
run the Apps Script test suite.

```bash
make test        # Go tests across all packages + Apps Script scenario tests
make install     # build gws-mcp, install binary, create/migrate secrets & DB, start user service
sudo deploy/install-cloudflared.sh   # once: installs cloudflared, asks for tunnel token
deploy/smoke-test.sh https://<your-hostname>
```

Show the `SYNC_SECRET` needed by Apps Script:

```bash
grep '^SYNC_SECRET=' ~/.config/gws-mcp/backend.env
```

Then follow [apps-script/README.md](apps-script/README.md) to set up `Core.gs`,
`Gmail.gs`, `Workspace.gs` and `Forms.gs` in Google Apps Script, accept the
permissions, and run `testWorkspaceApis` to check that every API answers.

`ENABLED_SERVICES` (default `all`) picks the services, and `TOOL_TIER`
(`core`, `extended`, `complete`) how many of their tools are listed (the
original Gmail tools are always listed); clients that cope badly with long tool
lists work well with `TOOL_TIER=core`.

### Upgrading from `school-email-sync`

`make install` handles upgrading an existing `school-email-sync` installation
automatically:

* Copies `~/.config/school-email-sync/backend.env` → `~/.config/gws-mcp/backend.env`
  (legacy env vars `ATTACHMENT_FETCH_URL`, `ATTACHMENT_FETCH_SECRET`, and
  `MCP_ALLOW_SEND` continue to work).
* Stops and disables `school-email-sync.service`, copies `mail.db` →
  `~/.local/state/gws-mcp/workspace.db`, and automatically migrates schema v4 → v5
  in place with zero data loss.
* Existing HTTP routes, MCP tool names, and Apps Script Script Properties remain
  backward-compatible. When updating Apps Script, split `Code.gs` into `Core.gs`
  and `Gmail.gs` (see [apps-script/README.md](apps-script/README.md#upgrading-from-codegs-v1x)),
  add `Workspace.gs` and `Forms.gs`, paste the new `appsscript.json`, accept the
  new permissions, and publish a new web app version.
* All services are enabled unless `backend.env` sets `ENABLED_SERVICES`; an
  older file with `ENABLED_SERVICES=gmail` keeps only Gmail until you change it
  to `all`.
* Re-run `deploy/install-chatgpt-tunnel.sh` (it automatically reuses your
  existing tunnel ID and OpenAI runtime key) and click **Refresh** on the
  connector in ChatGPT.

---

## MCP Endpoint & Tools

The backend serves the [Model Context Protocol](https://modelcontextprotocol.io)
(Streamable HTTP, stateless JSON) at `http://127.0.0.1:8767/mcp`. It is loopback
only, rejects non-loopback `Host`/`Origin` headers (DNS-rebinding guard), and is
never routed through Cloudflare.

Connect it to:
* **ChatGPT** via OpenAI's Secure MCP Tunnel (`deploy/install-chatgpt-tunnel.sh --tunnel-id tunnel_...`), or
* **Local MCP clients** (Claude Code, Codex, Cursor, etc.) directly at `http://127.0.0.1:8767/mcp`.

### Gmail tools

| Tool | Kind | What it does |
| --- | --- | --- |
| `search_emails` | read | Search or list mail, newest first, with Gmail-style operators (`from:`, `to:`, `subject:`, `label:`, `category:`, `filename:`, `is:`, `in:`, `has:attachment`, `after:`/`before:`, `newer_than:`/`older_than:`, `"phrase"`, `a OR b`, `word*`, and `-` exclusions) |
| `get_email` | read | Read one email: headers, labels, attachments metadata, plain-text body |
| `get_emails` | read | Read up to 25 emails in one call |
| `get_thread` | read | Read a full conversation, oldest first, with each message's attachments |
| `get_attachment` | read | Download one attachment on demand through Apps Script and return text (PDF, `.docx`, text/CSV/HTML) or image (PNG/JPEG/GIF/WebP); never stored on disk |
| `search`, `fetch` | read | OpenAI deep-research compatible search/fetch tools |
| `list_labels` | read | List mailbox labels with total and unread counts |
| `list_drafts`, `get_draft` | read | Browse and read Gmail's **Drafts** folder |
| `mailbox_status` | read | Sync health, counts, stored date range, bridge mode, outgoing queue |
| `list_outgoing` | read | Inspect queued outbound actions and their status |
| `send_email` | write | Queue a new email (supports `send_at` scheduling and `attachments` from synced mail) |
| `reply_to_email` | write | Queue a reply or reply-all in an existing Gmail thread |
| `forward_email` | write | Forward an email with its attachments and optional note (or `as_draft`) |
| `create_draft` | write | Save a new draft or draft reply in Gmail's Drafts folder without sending |
| `update_draft` | write | Edit a draft's recipients, subject, body, or attachments (optimistically checked against Gmail edits) |
| `send_draft` | write | Send an existing draft (supports `send_at` scheduling) |
| `delete_draft` | write | Permanently delete a draft (after the cancel window) |
| `update_emails` | write | Mark read/unread, star, mark important, archive/unarchive, add/remove labels, trash/untrash (up to 100 targets) |
| `cancel_email` | write | Cancel any queued pending action before Apps Script performs it |
| `list_gmail_filters` | read | List Gmail filters with label names (live through Apps Script) |
| `manage_gmail_filter` | write | Create, update, delete filters, or apply one to existing mail (with dry run) |
| `manage_gmail_label` | write | Create, rename/recolor or delete labels |
| `manage_vacation_responder` | write | Read or set the vacation auto-reply |

### Drive, Docs, Sheets, Slides, Forms, Calendar, Tasks and Contacts tools

These tools call Google live through Apps Script (nothing is stored on the
server). Tool names and arguments follow the Python
[google_workspace_mcp](https://github.com/taylorwilsdon/google_workspace_mcp)
server, so prompts written for it carry over. See [docs/tools.md](docs/tools.md)
for every tool, or run `gws-mcp tools`.

Speed depends on the bridge: with the Web App deployed a call takes a few
seconds; in relay mode it waits for the next 1-minute trigger, and a tool that
times out asks the model to retry (writes are never performed twice: a retry
with the same arguments collects the earlier result).

Built-in safety:
* Write tools are annotated as non-read-only; `MCP_ALLOW_WRITE=false` (or legacy
  `MCP_ALLOW_SEND=false`) hides all write tools for read-only access.
* Outbound sends and draft deletions wait `MCP_SEND_DELAY_SECONDS` (default 60 s)
  before Apps Script executes them so mistakes can be cancelled.
* `update_emails` applies optimistically to the local index and rolls back
  automatically if cancelled or permanently failed.
* All retrieved Workspace content is explicitly marked as untrusted data in MCP
  server instructions.
* Binary attachments are also available as MCP resources
  (`gmail-attachment://{message_id}/{attachment_id}`) for clients that support
  MCP resources.

---

## On-Demand Bridge: Web App vs. Relay

Because Google credentials exist only inside Apps Script, on-demand operations
(Gmail attachments via v1 protocol, and future Drive/Docs/Slides reads via v2
RPC) use one of two modes chosen by `BRIDGE_WEBAPP_URL` (legacy:
`ATTACHMENT_FETCH_URL`):

* **Web App (recommended, ~2–5 s):** HMAC-SHA256 signed POST to Apps Script's
  `/exec` deployment with timestamp window (2 min), nonce replay cache (10 min),
  and signed response verification (status, payload, MIME type and file name).
  The nonce check uses Apps Script's `CacheService`, which has no atomic
  check-and-set, so two copies of one signed request arriving at the same
  moment could both run; that needs someone who captured a request in transit
  (it travels only over TLS to Google) within its 2-minute window.
* **Relay (zero extra deployment, ~1 min):** Requests ride along on Apps Script's
  1-minute `POST /v1/actions/poll` and responses post back over `SYNC_SECRET`
  (`/v1/attachments/relay/{id}` and `/v1/rpc/relay/{id}`). Ideal when a school
  Workspace admin blocks anonymous Web App deployments.

Writes are never performed twice by the bridge itself: a claimed relay
request is not offered again, an identical retry collects the earlier result
(kept 5 minutes), and a write tool that made several calls and ended with an
unknown outcome refuses the first identical retry and asks the model to check
the current state first.

PDF conversion (`pdftotext` / `pdftoppm`) runs in memory via stdin/stdout inside
a `bubblewrap` (`bwrap`) sandbox with no network, no home directory, and raised
`oom_score_adj`.

---

## Core & Gmail HTTP API

All bodies are JSON with `Authorization: Bearer <secret>`. Local client routes
refuse requests arriving through Cloudflare (`Cf-*` / `X-Forwarded-For`) unless
`ALLOW_REMOTE_CLIENT_API=true`.

| Endpoint | Role | Purpose |
| --- | --- | --- |
| `GET /healthz` | public | `{"ok":true}` when SQLite answers |
| `GET /v1/sync/ping` | SYNC | Auth check, version, enabled `services`, `serverTime` |
| `POST /v1/actions/poll` | SYNC | Claim ready actions across all services (+ relay requests) |
| `POST /v1/actions/{id}/complete` | SYNC | Mark an action done (idempotent) |
| `POST /v1/actions/{id}/fail` | SYNC | Report failure (retryable → exponential backoff) |
| `POST /v1/attachments/relay/{id}` | SYNC | Deliver relayed Gmail attachment |
| `POST /v1/rpc/relay/{id}` | SYNC | Deliver relayed generic v2 Workspace RPC result |
| `POST /v1/actions` | API (local) | Queue an outbound action for any registered service |
| `GET /v1/actions[?service=&status=]` | API (local) | Inspect queued actions |
| `GET /v1/actions/{id}`, `POST /v1/actions/{id}/cancel` | API (local) | Read or cancel a pending action |
| `POST /v1/sync/{messages,message,known,state,labels,drafts,attachments}` | SYNC | Gmail sync ingestion endpoints |
| `GET /v1/messages`, `GET /v1/messages/{id}`, `GET /v1/threads/{id}`, `GET /v1/stats` | API (local) | Gmail local query endpoints |

---

## Service management & Backup

```bash
systemctl --user status gws-mcp             # backend
systemctl --user restart gws-mcp
journalctl --user -u gws-mcp -f             # logs

systemctl --user status gws-mcp-chatgpt     # OpenAI Secure MCP Tunnel
systemctl status cloudflared                # Cloudflare Tunnel

deploy/backup.sh                            # consistent VACUUM INTO snapshot -> ~/backups/gws-mcp/
deploy/smoke-test.sh https://<hostname>     # non-destructive deployment verification
```

---

## Development

```bash
make test               # all Go package tests + Apps Script Node scenario tests
make test-go            # Go unit & HTTP/MCP tests across all internal packages
make test-apps-script   # apps-script/*.gs under Node with fake Google APIs vs real gws-mcp
VERBOSE=1 make test-apps-script
```

Ready to add Google Drive, Docs, Slides, Sheets, or Calendar? Start with
[docs/adding-a-service.md](docs/adding-a-service.md).

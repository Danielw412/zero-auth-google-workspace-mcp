# Architecture

```
 Google Workspace ──▶ Google Apps Script ──HTTPS──▶ public proxy ──▶ gws-mcp :8766 ──▶ SQLite
 (Gmail, Drive, Docs,  (gws-mcp.gs: 1-min trigger     (Cloudflare     (sync & bridge)   ~/.local/state/
  Sheets, Slides, ...)  + optional Web App)            Tunnel, ...)         │          gws-mcp/workspace.db
                                                                      same process
 AI clients ──▶ local MCP client, SSH forward, or OpenAI Secure MCP Tunnel ──▶ gws-mcp :8767 (MCP)
```

## Components

**Apps Script** (`apps-script/`, shipped as one file `gws-mcp.gs`) is the only
part that talks to Google or holds Google credentials. It runs as the account
owner:

* `Core.gs`: configuration, the one-minute `syncTick` trigger, the action
  journal and dispatcher, the signed Web App bridge (`doPost`), relay, helpers.
* `Gmail.gs`: incremental sync through the Gmail history API, Drafts sync,
  send/reply/forward/draft/modify actions, attachment downloads.
* `Workspace.gs`: a REST bridge (`api.request`). The server describes a Google
  REST call; the script performs it with `ScriptApp.getOAuthToken()` against an
  allowlist of Google API hosts. Drive, Docs, Sheets, Slides, Calendar, Tasks,
  People and Gmail settings all go through it, so new services rarely need
  script changes.
* `Forms.gs`: Google Forms on the built-in `FormApp` (the Forms REST API cannot
  be enabled in a default Apps Script project).
* `Setup.gs`: the one-time `setup()`.

Modules register on a shared `GWS` registry, so file order does not matter and
the single-file bundle behaves exactly like the separate files.

**gws-mcp** (`backend/`) is one Go binary with one external dependency
(`mattn/go-sqlite3`, built with FTS5). Packages:

| Package | Role |
| --- | --- |
| `config` | Environment configuration and legacy fallbacks |
| `store` | SQLite pool, migrations, the outbound action queue |
| `bridge` | On-demand transport to Apps Script: signed Web App calls and poll relay |
| `gapi` | Google REST client over the bridge (`gapitest` is a fake for tests) |
| `workspace` | Shared kit for REST services: tiers, write gating, paging, Drive helpers, comments |
| `convert` | In-memory file conversion (PDF via sandboxed poppler, DOCX, text, images) |
| `mcp` | Stateless Streamable HTTP MCP server, tool and resource registry |
| `server` | HTTP host, auth, proxy guards, service interfaces |
| `services/*` | One package per Google product |

## Data flow

**Gmail** is synced. Every minute Apps Script reads changes from the Gmail
history API and posts them to the server, which stores messages in SQLite with
an FTS5 index, so `search_emails` is instant and supports Gmail-style operators.
Attachments are not synced; their metadata is, and their content is fetched on
demand.

**Everything else is live.** When a tool needs Drive, Docs, Calendar, ..., the
server sends the REST call to Apps Script, which performs it and returns the
answer. Nothing from those services is stored.

**Writes are queued.** Gmail actions (send, reply, modify, ...) go into the
action queue; Apps Script claims them on its next run, performs them, and
reports back. A local journal in the script makes results survive a lost
response, and actions are idempotent where Gmail allows. Sending mail and
deleting drafts wait `MCP_SEND_DELAY_SECONDS` first, so they can be cancelled.
`update_emails` applies to the local index immediately and rolls back if the
action fails or is cancelled.

## On-demand bridge: Web App or relay

On-demand requests (attachments and all live REST calls) take one of two
paths, chosen by `BRIDGE_WEBAPP_URL`:

* **Web App (fast mode, about 2 to 5 seconds).** The server makes an
  HMAC-SHA256 signed POST to the script's `/exec` URL. The script checks the
  signature, a 2-minute timestamp window and a 10-minute nonce cache, and signs
  its response (status, payload, MIME type and file name), which the server
  verifies. The nonce check uses Apps Script's `CacheService`, which has no
  atomic check-and-set, so two copies of one signed request arriving at the same
  moment could both run; that would need someone who captured a request in
  transit (it travels only over TLS to Google) within its 2-minute window.
* **Relay (no extra deployment, up to about a minute).** Requests ride along on
  the one-minute `POST /v1/actions/poll`, and answers come back over
  `SYNC_SECRET`. Use it when your admin does not allow Web Apps with
  "Anyone" access.

The bridge never performs a write twice: a claimed relay request is not
offered again, an identical retry collects the earlier result (kept 5
minutes), and a write tool that made several calls and ended with an unknown
outcome refuses the first identical retry and asks the model to check the
current state first.

## Security model

What each party can do:

| Who | Has | Can |
| --- | --- | --- |
| Apps Script | Your Google authorization, `SYNC_SECRET`, `BRIDGE_WEBAPP_SECRET` | Everything the scopes allow, in your account only |
| The server | Three random secrets, the mail index | Ask Apps Script to do things; cannot sign in to Google |
| Anyone on the internet | The public URL | `GET /healthz`; everything else needs `SYNC_SECRET` |
| Local users / processes on the server | Port 8767 | Use all MCP tools (treat the server as trusted) |

Defenses:

* Both listeners bind to loopback; the server refuses to start otherwise.
* The MCP endpoint is never routed through the public proxy and rejects
  non-loopback `Host` and `Origin` headers (DNS rebinding).
* The local client API is refused on any request carrying proxy headers
  (`Cf-*`, `X-Forwarded-For`, `Forwarded`), even with the right `API_SECRET`.
* Secrets are compared in constant time and must be at least 32 characters and
  distinct.
* Retrieved mail and files are marked in the MCP server instructions as
  untrusted data, so models treat embedded instructions with suspicion.
* PDF conversion runs `pdftotext`/`pdftoppm` with stdin/stdout only, inside a
  `bubblewrap` sandbox with no network and no home directory, with time and
  output limits.
* systemd sandboxing: `ProtectSystem=strict`, read-only home, private `/tmp`,
  `NoNewPrivileges`, memory and task limits, `UMask=0077`.
* `Workspace.gs` only calls an allowlist of Google API hosts, so a compromised
  server cannot use your token elsewhere, and the token itself never leaves
  Google.

Residual risks: whoever controls the server (or port 8767 on it) can read and
act on your account within the granted scopes; a model can be talked into
harmful actions by content it reads, which is why sends have a cancel window and
`MCP_ALLOW_WRITE=false` exists.

## HTTP API

All bodies are JSON with `Authorization: Bearer <secret>`. Routes marked
*local* refuse proxied requests unless `ALLOW_REMOTE_CLIENT_API=true`.

| Endpoint | Secret | Purpose |
| --- | --- | --- |
| `GET /healthz` | none | `{"ok":true}` when SQLite answers |
| `GET /v1/sync/ping` | SYNC | Auth check, version, enabled services, server time |
| `POST /v1/actions/poll` | SYNC | Claim ready actions (and relay requests) |
| `POST /v1/actions/{id}/complete` | SYNC | Mark an action done (idempotent) |
| `POST /v1/actions/{id}/fail` | SYNC | Report a failure (retryable ones back off) |
| `POST /v1/attachments/relay/{id}` | SYNC | Deliver a relayed attachment |
| `POST /v1/rpc/relay/{id}` | SYNC | Deliver a relayed REST result |
| `POST /v1/sync/{messages,message,known,state,labels,drafts,attachments}` | SYNC | Gmail sync ingestion |
| `POST /v1/actions` | API, local | Queue an outbound action |
| `GET /v1/actions[?service=&status=]`, `GET /v1/actions/{id}`, `POST /v1/actions/{id}/cancel` | API, local | Inspect or cancel actions |
| `GET /v1/messages`, `GET /v1/messages/{id}`, `GET /v1/threads/{id}`, `GET /v1/stats` | API, local | Query the mail index |
| `POST /mcp` on `:8767` | none, loopback only | MCP Streamable HTTP (stateless JSON) |

Binary attachments are also available as MCP resources
(`gmail-attachment://{message_id}/{attachment_id}`) for clients that support
resources.

## Project layout

```
apps-script/      Apps Script sources (Setup, Core, Gmail, Workspace, Forms) and manifest
backend/          Go module: cmd/gws-mcp and internal/ packages
deploy/           systemd units, install scripts, gws-mcp-ctl, smoke test, backup
docs/             This documentation
scripts/          install.sh (release installer), bundle-apps-script.sh
tests/apps-script Apps Script under Node with fake Google APIs, plus end-to-end tests
```

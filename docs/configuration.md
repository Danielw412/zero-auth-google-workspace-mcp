# Configuration

## Server settings

The server reads `~/.config/gws-mcp/backend.env` (mode 0600). The installer
creates it with random secrets. Change settings with

```bash
gws-mcp-ctl set KEY=VALUE [KEY=VALUE ...]
```

which edits the file, restarts the service, and restores the previous file if
the server does not come back up. You can also edit the file directly and run
`gws-mcp-ctl restart`. [`.env.example`](../.env.example) has every setting with
comments.

### Secrets

| Setting | Purpose |
| --- | --- |
| `SYNC_SECRET` | Shared with Apps Script. Lets it push mail and poll for work. |
| `API_SECRET` | For local tools only (the HTTP client API). Never give it to Apps Script; it is refused through any proxy. |
| `BRIDGE_WEBAPP_SECRET` | Shared with the Apps Script Web App (fast mode). Signs every request and response. |

All are 64 hex characters (`gws-mcp gen-secret` makes one) and must differ
from each other. To rotate `SYNC_SECRET` or `BRIDGE_WEBAPP_SECRET`, set a new
value, run `gws-mcp-ctl apps-script`, paste the block into Apps Script, and run
`setup` again.

### Services and tools

| Setting | Default | |
| --- | --- | --- |
| `ENABLED_SERVICES` | `all` | Comma-separated list of `gmail`, `drive`, `docs`, `sheets`, `slides`, `forms`, `calendar`, `tasks`, `contacts` |
| `TOOL_TIER` | `complete` | `core` (50 tools), `extended` (80) or `complete` (110) |
| `MCP_ALLOW_WRITE` | `true` | `false` hides every tool that changes data |
| `MCP_SEND_DELAY_SECONDS` | `60` | Cancel window for sending mail and deleting drafts (0 to 900) |
| `MCP_SERVER_NAME` | `gws-mcp` | Name reported to MCP clients |
| `MCP_SERVER_TITLE` | `Google Workspace (Zero-Auth)` | Title reported to MCP clients |

### Addresses

| Setting | Default | |
| --- | --- | --- |
| `LISTEN_ADDR` | `127.0.0.1:8766` | Sync API (published through your tunnel). Must be a loopback address. |
| `MCP_LISTEN_ADDR` | `127.0.0.1:8767` | MCP endpoint, loopback only. `off` disables it. |
| `PUBLIC_URL` | | Your public address; set by `gws-mcp-ctl apps-script` and used by `gws-mcp-ctl status`. |
| `BRIDGE_WEBAPP_URL` | | Apps Script Web App `/exec` URL for fast mode; set by `gws-mcp-ctl webapp`. Empty means relay through the one-minute trigger. |
| `ALLOW_REMOTE_CLIENT_API` | `false` | Allow the client API through the tunnel. Not recommended. |

### Limits and tuning

| Setting | Default | |
| --- | --- | --- |
| `ATTACHMENT_MAX_BYTES` | `10485760` | Largest attachment, file or API response (1 KiB to 25 MiB) |
| `ATTACHMENT_FETCH_TIMEOUT_SECONDS` | `40` | How long to wait for Apps Script (5 to 300) |
| `ATTACHMENT_CONVERT_TIMEOUT_SECONDS` | `15` | Text extraction and image conversion (5 to 300) |
| `ACTION_LEASE_SECONDS` | `600` | How long Apps Script holds a claimed action before it is offered again |
| `ACTION_MAX_ATTEMPTS` | `5` | Attempts for temporary failures |
| `DB_PATH` | `~/.local/state/gws-mcp/workspace.db` | SQLite database |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |

The legacy names `ATTACHMENT_FETCH_URL`, `ATTACHMENT_FETCH_SECRET` and
`MCP_ALLOW_SEND` from older versions still work.

## Apps Script settings

`setup` stores these as **Script Properties** (⚙️ Project Settings → Script
Properties), where you can also edit them by hand:

| Property | |
| --- | --- |
| `BACKEND_URL` | `https://<your-hostname>`, no path (required) |
| `SYNC_SECRET` | Same as on the server (required) |
| `BRIDGE_WEBAPP_SECRET` | Same as on the server (needed for fast mode) |
| `INITIAL_SYNC_DAYS` | How far back the first sync imports mail (default 30) |
| `BACKFILL_DAYS` | How far back `startBackfill` imports (default 365) |
| `MAX_FETCH_PER_RUN` | Messages read per one-minute run (default 80) |
| `ACTIONS_PER_RUN` | Queued actions performed per run (default 5) |
| `SKIP_LABELS` | Mail that is not synced (default `DRAFT,SPAM,TRASH,CHAT`; drafts are synced separately) |

## Google permissions

`appsscript.json` requests these scopes. Google shows them when you run
`setup`. To grant less, delete scopes you do not need before running `setup`,
and set `ENABLED_SERVICES` on the server to match.

| Scope | Used for | Service |
| --- | --- | --- |
| `https://mail.google.com/` | Sync, send, drafts, labels (the script never permanently deletes mail) | gmail |
| `…/auth/gmail.settings.basic` | Filters and vacation responder | gmail |
| `…/auth/drive` | Files, folders, sharing, comments; search and export for Docs/Sheets/Slides | drive (also used by docs, sheets, slides) |
| `…/auth/documents` | Google Docs | docs |
| `…/auth/spreadsheets` | Google Sheets | sheets |
| `…/auth/presentations` | Google Slides | slides |
| `…/auth/forms` | Google Forms | forms |
| `…/auth/calendar` | Google Calendar | calendar |
| `…/auth/tasks` | Google Tasks | tasks |
| `…/auth/contacts`, `…/auth/contacts.other.readonly`, `…/auth/directory.readonly` | Contacts, "other contacts", Workspace directory | contacts |
| `…/auth/script.external_request` | Talking to your server and to Google's REST APIs | always |
| `…/auth/script.scriptapp` | The one-minute trigger and the token for REST calls | always |

The manifest also turns on the matching **advanced services** (Gmail, Drive,
Docs, Sheets, Slides, Calendar, Tasks, People). That is what enables each REST
API in the script's hidden Google Cloud project, without a Cloud Console visit.

## Files

| Path | Contents |
| --- | --- |
| `~/.local/bin/gws-mcp`, `~/.local/bin/gws-mcp-ctl` | Binary and helper |
| `~/.local/share/gws-mcp/current` | The installed release (scripts, docs, Apps Script files) |
| `~/.config/gws-mcp/backend.env` | Settings and secrets (0600) |
| `~/.local/state/gws-mcp/workspace.db` | Mail index and action queue (0600, directory 0700) |
| `~/.config/systemd/user/gws-mcp.service` | The service |
| `/etc/cloudflared/gws-mcp.env`, `/etc/systemd/system/cloudflared.service` | Cloudflare Tunnel token (root, 0600) and service |
| `~/.config/gws-mcp/chatgpt-tunnel.env`, `~/.config/tunnel-client/gws-mcp.yaml`, `~/.config/systemd/user/gws-mcp-chatgpt.service` | ChatGPT tunnel key, profile and service |
| `~/backups/gws-mcp/` | Snapshots from `gws-mcp-ctl backup` (newest 14 kept) |

The service runs with systemd sandboxing (read-only home except its state
directory, private `/tmp`, no new privileges) and a 256 MB memory cap.

# Zero-Auth Google Workspace MCP

[![Release](https://img.shields.io/github/v/release/Danielw412/zero-auth-google-workspace-mcp)](https://github.com/Danielw412/zero-auth-google-workspace-mcp/releases/latest)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Give AI assistants such as Claude, ChatGPT, Codex and Cursor access to your
**Gmail, Drive, Docs, Sheets, Slides, Forms, Calendar, Tasks and Contacts**
without creating a Google Cloud project, an OAuth client or an API key.

It is made for accounts where the usual Google connectors are not an option,
such as school or work accounts that cannot create OAuth apps, and it works
just as well with a personal Gmail account. A small Google Apps Script runs
inside your own Google account and does every Google call. A single Go binary
on your Linux server serves the [Model Context Protocol](https://modelcontextprotocol.io)
(MCP) tools. **No Google credentials are ever stored on the server.**

> Running this needs only what any account owner can do: create an Apps
> Script project and authorize it. If your school or employer has rules about
> connecting AI tools to your account, follow them.

## How it works

```
                 your Google account                        your Linux server
 ┌──────────────────────────────────────────┐        ┌───────────────────────────────┐
 │ Gmail, Drive, Docs, Sheets, Calendar, ...│        │  gws-mcp                       │
 │        ▲                                 │ HTTPS  │   :8766 sync API ◀── tunnel    │
 │        │ your own authorization          │───────▶│   :8767 MCP (local only)       │
 │  Apps Script (gws-mcp.gs)                │        │   SQLite: synced mail index    │
 │  runs every minute + on demand           │        └───────────────▲───────────────┘
 └──────────────────────────────────────────┘                        │ MCP
                                                       Claude Code, Codex, Cursor,
                                                       ChatGPT (via OpenAI tunnel)
```

* **Apps Script** syncs your mail to the server every minute and performs
  every Drive/Docs/Calendar/... request the server asks for, using your own
  authorization. Google tokens never leave Google.
* **gws-mcp** keeps a full-text index of your mail for instant search, queues
  outgoing actions (sending mail waits 60 seconds so you can cancel it), and
  serves 110 MCP tools on `127.0.0.1` only.
* Apps Script reaches the server through a public HTTPS address (a free
  Cloudflare Tunnel is the easy way). Only the sync API is exposed; the MCP
  endpoint never is.

More detail: [docs/architecture.md](docs/architecture.md).

## What you need

* A **Linux server that stays on**, with systemd, on amd64 or arm64: a small
  VPS, a home server or a Raspberry Pi. It typically uses 20 to 50 MB of memory.
* A **Google account** that can open [script.google.com](https://script.google.com).
* A **public HTTPS address** for the server. The guide uses a free
  [Cloudflare Tunnel](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/),
  which needs a domain on Cloudflare. [Tailscale Funnel or your own reverse
  proxy](docs/public-url.md#other-options) work too.
* An **MCP client**: Claude Code, Codex, Cursor, VS Code, ChatGPT, ...

## Quick start

Setup takes about 15 minutes. Run the server commands as your normal user, not root.

### 1. Install the server

```bash
curl -fsSL https://github.com/Danielw412/zero-auth-google-workspace-mcp/releases/latest/download/install.sh | bash
```

This downloads the latest release, checks its checksum, creates random
secrets, and starts `gws-mcp` as a systemd user service. It also installs
`gws-mcp-ctl`, the helper used in the next steps. (Optional, for reading PDF
attachments: `sudo apt install poppler-utils bubblewrap`.)

### 2. Give the server a public HTTPS address

With a domain on Cloudflare:

1. In the [Cloudflare dashboard](https://dash.cloudflare.com), open
   **Zero Trust → Networks → Tunnels → Create a tunnel → Cloudflared**, name
   it (for example `gws-mcp`) and copy the install command it shows.
2. On the server, run the command below and paste what you copied when asked:
   ```bash
   gws-mcp-ctl cloudflared
   ```
3. Back in the dashboard, add a **public hostname**, for example
   `mcp.example.com`, with service **HTTP** and URL **`localhost:8766`**.

Step by step, and other options: [docs/public-url.md](docs/public-url.md).

### 3. Connect your Google account

1. Download **`gws-mcp.gs`** and **`appsscript.json`** from the
   [latest release](https://github.com/Danielw412/zero-auth-google-workspace-mcp/releases/latest).
2. Open [script.google.com](https://script.google.com) → **New project**.
3. ⚙️ **Project Settings** → tick **Show "appsscript.json" manifest file in
   editor**. Back in the **Editor**, replace everything in `appsscript.json`
   with the downloaded file, and everything in `Code.gs` with `gws-mcp.gs`.
4. On the server, print your settings:
   ```bash
   gws-mcp-ctl apps-script https://mcp.example.com
   ```
   Copy the `var SETUP = { ... };` lines it prints over the `SETUP` block at
   the top of `Code.gs`.
5. Press **Ctrl+S**, pick **`setup`** in the function menu next to **▶ Run**,
   and click **Run**.
6. Google asks for permission. Because the script is your own, it shows
   *"Google hasn't verified this app"*: click **Advanced → Go to (your project) →
   Allow**.

The log should end with **`Setup complete`**. Gmail starts syncing within a
minute, beginning with the last 30 days. If a step fails, the log says why; see
[docs/troubleshooting.md](docs/troubleshooting.md).

### 4. Connect your AI app

```bash
gws-mcp-ctl clients
```

prints the exact configuration for Claude Code, Codex, Cursor and VS Code. For
Claude Code, for example:

```bash
claude mcp add --transport http --scope user google-workspace http://127.0.0.1:8767/mcp
```

The MCP endpoint only listens on the server itself. To use it from your laptop
(Windows, macOS or Linux), forward it over SSH, or connect ChatGPT through
OpenAI's Secure MCP Tunnel: [docs/clients.md](docs/clients.md).

### 5. Check

```bash
gws-mcp-ctl status
```

Every line should say `ok`. Then ask your assistant *"What are my five newest emails?"*

### Optional: fast mode

Without more setup, Drive, Docs, Calendar and attachment requests wait for the
next one-minute Apps Script run. To answer them in a few seconds instead,
deploy the script as a Web App:

1. In Apps Script: **Deploy → New deployment → ⚙️ → Web app**, with
   **Execute as: Me** and **Who has access: Anyone**. Click **Deploy** and copy the
   URL ending in `/exec`.
2. On the server:
   ```bash
   gws-mcp-ctl webapp https://script.google.com/macros/s/.../exec
   ```

"Anyone" only lets requests in; each one must carry a signature made with a
secret only your server and your script know. Some school accounts do not
offer "Anyone"; then skip this, everything still works. Details:
[docs/architecture.md](docs/architecture.md#on-demand-bridge-web-app-or-relay).

## What your assistant can do

| Service | Tools |
| --- | --- |
| **Gmail** | Instant full-text search with Gmail operators, read emails and threads, attachments as text or images (PDF, Word, images), send, reply and forward with a cancel window, scheduled send, drafts, labels, archive, trash, filters, vacation responder |
| **Drive** | Search, list folders and shared drives, read any file as text, upload, import to Docs/Sheets/Slides, copy, move, rename, trash, sharing |
| **Docs** | Read as text or Markdown, create, insert and format text, find and replace, tables, images, headers and footers, comments, PDF export |
| **Sheets** | Read and write ranges, formulas, formatting, conditional formatting, tabs, tables, comments |
| **Slides** | Read decks, render slides to images, batch updates, comments |
| **Forms** | Create and edit forms and quizzes, read responses |
| **Calendar** | Calendars, events (recurring, Meet links, attendees), free/busy, out of office, focus time |
| **Tasks** | Task lists and tasks with subtasks and due dates |
| **Contacts** | Search contacts and the Workspace directory, create and edit contacts and groups |

That is 110 tools; [docs/tools.md](docs/tools.md) lists them all. Tool names
and arguments follow the popular Python
[google_workspace_mcp](https://github.com/taylorwilsdon/google_workspace_mcp)
server, so prompts written for it carry over.

Too many tools for your client? `gws-mcp-ctl set TOOL_TIER=core` keeps the 50
most useful ones (`extended`: 80). Only want some services?
`gws-mcp-ctl set ENABLED_SERVICES=gmail,drive,calendar`.

## Safety and privacy

* **Your data stays yours.** Mail is indexed in a SQLite file on your server
  (mode 0600). Drive, Docs, Calendar and other content is fetched live and not
  stored. Nothing is sent anywhere else.
* **No Google credentials on the server.** The server holds three random
  secrets: one shared with Apps Script, one for the optional Web App, and one
  for local tools. None of them can be used to sign in to Google.
* **Read-only mode:** `gws-mcp-ctl set MCP_ALLOW_WRITE=false` hides every tool
  that changes anything.
* **Undo window:** sent mail and deleted drafts wait 60 seconds
  (`MCP_SEND_DELAY_SECONDS`) and can be cancelled with `cancel_email`.
* **Prompt-injection hygiene:** every email and file is marked to the model as
  untrusted data, not instructions.
* **Small attack surface:** loopback-only listeners, the MCP endpoint is never
  published, the public sync API needs a 256-bit secret, PDF conversion runs in
  a network-less `bubblewrap` sandbox, and the service runs sandboxed under
  systemd.

The script asks for broad Google permissions so all tools work. To grant less,
remove scopes from `appsscript.json` and the matching services from
`ENABLED_SERVICES` ([docs/configuration.md](docs/configuration.md#google-permissions)).

## Everyday use

| Command | What it does |
| --- | --- |
| `gws-mcp-ctl status` | Check the service, tunnel, MCP endpoint and public URL |
| `gws-mcp-ctl logs` | Follow the server log |
| `gws-mcp-ctl set KEY=VALUE` | Change a setting and restart (rolls back if the server will not start) |
| `gws-mcp-ctl backup` | Compressed database snapshot to `~/backups/gws-mcp` |
| `gws-mcp-ctl update` | Install the latest release |
| `gws-mcp-ctl clients` | Show MCP client configuration |

Useful functions in the Apps Script editor (pick one, then **Run**):
`showStatus`, `startBackfill` (import older mail, 365 days by default),
`runFullSyncNow`, `removeTrigger` (pause) and `installTrigger` (resume).

## Updating

```bash
gws-mcp-ctl update
```

Settings, secrets and the mail database are kept. When the release notes say
the Apps Script changed, paste the new `gws-mcp.gs` over the old one (leave its
`SETUP` block empty: your settings are already saved in the project) and, if you
use fast mode, publish a new Web App version (**Deploy → Manage deployments →
Edit → Version: New version**).

## Uninstalling

```bash
systemctl --user disable --now gws-mcp gws-mcp-chatgpt 2>/dev/null
rm -f ~/.local/bin/gws-mcp ~/.local/bin/gws-mcp-ctl ~/.config/systemd/user/gws-mcp*.service
rm -rf ~/.local/share/gws-mcp ~/.config/gws-mcp ~/.local/state/gws-mcp   # settings and mail index
sudo systemctl disable --now cloudflared && sudo rm -f /etc/systemd/system/cloudflared.service /etc/cloudflared/gws-mcp.env
```

In Apps Script, run `removeTrigger` and delete the project; then remove its
access at [myaccount.google.com/connections](https://myaccount.google.com/connections).

## Documentation

| Guide | Contents |
| --- | --- |
| [docs/public-url.md](docs/public-url.md) | Cloudflare Tunnel step by step, Tailscale Funnel, your own reverse proxy |
| [apps-script/README.md](apps-script/README.md) | The Apps Script side: setup, helper functions, Web App, updating |
| [docs/clients.md](docs/clients.md) | Claude Code, Codex, Cursor, VS Code, Claude Desktop, ChatGPT, remote computers |
| [docs/configuration.md](docs/configuration.md) | Every setting, Google permissions, file locations |
| [docs/troubleshooting.md](docs/troubleshooting.md) | Common problems and fixes |
| [docs/architecture.md](docs/architecture.md) | Design, security model, sync and bridge protocols, HTTP API |
| [docs/tools.md](docs/tools.md) | Every MCP tool |
| [docs/development.md](docs/development.md) | Building from source, tests, releases |
| [docs/adding-a-service.md](docs/adding-a-service.md) | Adding another Google service |

## Limitations

* The server runs on **Linux with systemd**. MCP clients can run anywhere.
* Without fast mode, on-demand requests take up to about a minute.
* Apps Script has daily quotas. Workspace accounts have generous limits;
  busy personal accounts can occasionally hit the daily trigger runtime limit
  ([troubleshooting](docs/troubleshooting.md#apps-script-quotas)).
* Not available, because they need a standard Google Cloud project: Google
  Chat, managing Apps Script projects, Programmable Search, and resumable Drive
  upload URLs. Uploads go through Apps Script: about 6 MB inline, up to 49 MB
  from a public URL.

## License

[MIT](LICENSE)

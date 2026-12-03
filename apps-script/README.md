# Zero-Auth Google Workspace MCP — Google Apps Script Bridge

This folder is the half of the system that runs **inside your Google account**
(personal or restricted school/Workspace account). It is the only part that
touches Google Workspace APIs or holds Google credentials.

## Modular layout

Google Apps Script projects natively support multiple `.gs` files sharing one
global V8 scope. Modules register themselves with `Core.gs` via the
order-independent `GWS` registry:

| File | Purpose |
| --- | --- |
| `appsscript.json` | Manifest: enabled Advanced Services and exact OAuth scopes |
| `Core.gs` | Shared runtime: config, HTTP client (`api_`), backoff, `syncTick()`, action journal & dispatcher, HMAC-signed `doPost`/`doGet` bridge (v1 attachments + v2 generic Workspace RPC), poll relay, and core helpers |
| `Gmail.gs` | Gmail module: incremental history sync, Drafts sync, send/reply/forward/draft/modify actions, attachment downloads & backfill, Gmail helpers |
| `Workspace.gs` | Google REST bridge (`api.request`): performs Drive, Docs, Sheets, Slides, Calendar, Tasks, People (Contacts) and Gmail-settings API calls for the backend with **your own** OAuth token (`ScriptApp.getOAuthToken()`); only Google API hosts are reachable, and the token never leaves Google |
| `Forms.gs` | Google Forms module on the built-in `FormApp` (the Forms REST API cannot be enabled in a default Apps Script project) |

New services usually need no Apps Script code at all: the backend describes
the REST call and `Workspace.gs` performs it. See
[docs/adding-a-service.md](../docs/adding-a-service.md).

Every minute (`installTrigger`), `Core.gs`:

1. reports any previously unacknowledged outbound action results from its journal,
2. polls the Linux backend (`POST /v1/actions/poll`) for queued actions across all
   registered services and performs them,
3. serves any pending poll-relay requests (attachments or v2 RPC) when no Web
   App is deployed,
4. runs each registered service's `sync(run)` hook (for Gmail: labels, history
   API incremental changes, and Drafts).

When deployed as a Web App, `doPost` serves fast (~2–5 s) HMAC-SHA256 signed
on-demand requests for both Gmail attachments (`v: 1`) and generic Workspace RPC
(`v: 2`).

You will need two values from the server:

* **BACKEND_URL**: `https://<your-cloudflare-hostname>` (no trailing path)
* **SYNC_SECRET**: run this on the server and copy the value after `SYNC_SECRET=`:

  ```bash
  grep '^SYNC_SECRET=' ~/.config/gws-mcp/backend.env
  ```

  Never use `API_SECRET` here. It is for local tools on the server only.

---

## 1. Create the Apps Script project

1. Sign in to **your Google account** (check the avatar in the top right).
2. Open <https://script.google.com> → **New project**.
3. Rename it, e.g. `Zero-Auth Google Workspace MCP`.

A standalone project is right: it is not tied to any Doc or Sheet.

## 2. Copy the files

1. **Show the manifest:** ⚙️ **Project Settings** → tick **Show "appsscript.json"
   manifest file in editor**.
2. Open `appsscript.json`, select all, and replace it with
   `apps-script/appsscript.json`.
3. Rename the default `Code.gs` file to **`Core.gs`** and paste
   `apps-script/Core.gs`.
4. Click **+** next to **Files** → **Script** → name it **`Gmail`** (`Gmail.gs`)
   and paste `apps-script/Gmail.gs`.
5. Add **`Workspace`** (`Workspace.gs`) and **`Forms`** (`Forms.gs`) the same
   way. File order does not matter.
6. Press **Ctrl+S** (Save).

*(Alternative: if you use Google's [`clasp`](https://github.com/google/clasp)
CLI, you can push the `apps-script/` directory directly.)*

The manifest turns on these **advanced services**: Gmail, Drive (v3), Docs,
Sheets, Slides, Calendar, Tasks and People. Listing them is what makes Apps
Script enable each REST API in the project's hidden default Google Cloud
project, so `Workspace.gs` can call them; no Cloud Console visit or OAuth client
is needed. Under **Services** in the left sidebar you should see all eight. If
one is missing, click **+** next to Services and add it with the identifier
shown in `appsscript.json`.

## 3. Configure Script Properties

⚙️ **Project Settings** → **Script Properties** → **Add script property**:

| Property | Value |
| --- | --- |
| `BACKEND_URL` | `https://<your-hostname>` |
| `SYNC_SECRET` | the 64-character value from `backend.env` |

Click **Save script properties**.

`BRIDGE_WEBAPP_SECRET` (or legacy `ATTACHMENT_FETCH_SECRET`) is only needed if
you deploy the Web App (step 9).

Optional overrides (same names as `CORE_DEFAULTS` / `GMAIL_DEFAULTS`):
`INITIAL_SYNC_DAYS` (default 30), `BACKFILL_DAYS` (365), `MAX_FETCH_PER_RUN` (80),
`ACTIONS_PER_RUN` (5), `SKIP_LABELS` (`DRAFT,SPAM,TRASH,CHAT`).

## 4. Authorize permissions

1. In the editor's function menu (next to ▶ Run), choose **`testGmailRead`** and click **Run**.
2. Google shows **Authorization required** → **Review permissions** → choose your account.
3. If you see "Google hasn't verified this app": it is your own script. Click
   **Advanced** → **Go to … (unsafe)** and **Allow**.

Scopes in the default `appsscript.json` (remove the ones for services you do
not use, and set `ENABLED_SERVICES` on the server to match):

| Scope | Used for |
| --- | --- |
| `https://mail.google.com/` | Gmail sync, sending, drafts, labels (the script never permanently deletes mail) |
| `.../auth/gmail.settings.basic` | Gmail filters and the vacation responder |
| `.../auth/drive` | Drive files, folders, sharing, comments; Docs/Sheets/Slides search and export |
| `.../auth/documents` | Google Docs |
| `.../auth/spreadsheets` | Google Sheets |
| `.../auth/presentations` | Google Slides |
| `.../auth/calendar` | Google Calendar |
| `.../auth/tasks` | Google Tasks |
| `.../auth/contacts`, `.../auth/contacts.other.readonly`, `.../auth/directory.readonly` | Contacts, "other contacts", and the Workspace directory |
| `.../auth/forms` | Google Forms (FormApp) |
| `.../auth/script.external_request` | Calls to your backend and to Google's REST APIs |
| `.../auth/script.scriptapp` | The 1-minute trigger and the OAuth token used for REST calls |

Then run **`testWorkspaceApis`** (in `Workspace.gs`): it calls each REST API once
with your authorization and logs `OK` or the reason it failed. Nothing is
changed.

## 5. Test Gmail reading & sending

* Run **`testGmailRead`** (read-only; logs newest message headers, never bodies).
* Run **`testGmailSend`** (sends one test email to your own address).

## 6. Test the connection to the Linux backend

Run **`testBackendConnectivity`**. Expected log:

```
GET https://<host>/healthz -> HTTP 200 {"ok":true}
Authenticated ping OK: backend <version>, services [gmail], server time ...
Backend connectivity OK.
```

## 7. Install the recurring trigger

Run **`installTrigger`**. It installs one 1-minute time-driven trigger calling
`syncTick`. Safe to re-run; `removeTrigger` pauses syncing without losing state.

Optional: run **`runFullSyncNow`** once to kick off the initial import right away.

## 8. On-demand bridge Web App (recommended for fast attachments & RPC)

Without a Web App deployment, on-demand requests (like `get_attachment` or
future Drive/Docs reads) ride on the 1-minute sync trigger (relay mode). Deploying
the Web App makes them answer in ~2–5 seconds.

**Workspace domain check:** Some school/Workspace admins disable *Who has access:
Anyone*. If *Anyone* is missing in step 3, stop and use relay mode (leave
`BRIDGE_WEBAPP_URL` / `ATTACHMENT_FETCH_URL` unset in `backend.env`).

1. Generate a separate secret on the server:
   ```bash
   ~/.local/bin/gws-mcp gen-secret
   ```
2. In Apps Script: ⚙️ **Project Settings** → **Script Properties** → add
   `BRIDGE_WEBAPP_SECRET` (legacy `ATTACHMENT_FETCH_SECRET` also works) with that value.
3. **Deploy** → **New deployment** → gear icon → **Web app**:
   * **Execute as: Me**
   * **Who has access: Anyone**
   Copy the `/exec` URL.
4. Open the `/exec` URL in an incognito window. You should see JSON saying
   `POST only`, not a Google sign-in page.
5. Add to `~/.config/gws-mcp/backend.env` on the server:
   ```bash
   BRIDGE_WEBAPP_URL=https://script.google.com/macros/s/<id>/exec
   BRIDGE_WEBAPP_SECRET=<the value from step 1>
   ```
   Then run `systemctl --user restart gws-mcp` and `deploy/smoke-test.sh`.

**After editing any `.gs` file**, publish a new Web App version (**Deploy →
Manage deployments → Edit → Version: New version → Deploy**). The URL stays
the same.

## Manual helpers

| Function | Defined in | Purpose |
| --- | --- | --- |
| `testBackendConnectivity` | `Core.gs` | Check `/healthz`, auth, and enabled services |
| `testWorkspaceApis` | `Workspace.gs` | Check that every Google REST API is enabled and authorized |
| `runFullSyncNow` | `Core.gs` | Run one manual sync (~5 min budget), ignoring backoff |
| `installTrigger` / `removeTrigger` | `Core.gs` | Install or remove the 1-minute `syncTick` trigger |
| `showStatus` | `Core.gs` | Print sync status across all loaded modules (no secrets) |
| `resetSyncState` | `Core.gs` | Reset local sync cursors (keeps unreported action journal) |
| `testGmailRead` / `testGmailSend` | `Gmail.gs` | Verify Gmail read/send permissions |
| `startBackfill` | `Gmail.gs` | Import older mail (`BACKFILL_DAYS`, default 365) |
| `startAttachmentBackfill` | `Gmail.gs` | Populate attachment metadata for older synced mail |

## Adding the Workspace services to an existing project

1. Paste the new `appsscript.json`, `Core.gs` and `Gmail.gs`, and add
   `Workspace.gs` and `Forms.gs`.
2. Run any function (e.g. **`testWorkspaceApis`**) and accept the new
   permissions.
3. If you use the Web App, publish a **New version** (**Deploy → Manage
   deployments → Edit → Version: New version**). Old `Core.gs` versions sign RPC
   responses differently, so the backend refuses them until you do.
4. On the server, `ENABLED_SERVICES` should be `all` (or unset), or list the
   services you want. Restart with `systemctl --user restart gws-mcp`.

## Upgrading from `Code.gs` (v1.x)

1. Rename `Code.gs` → `Core.gs` and paste the new `apps-script/Core.gs`.
2. Add a new file `Gmail.gs` and paste `apps-script/Gmail.gs`.
3. Keep all existing Script Properties (`BACKEND_URL`, `SYNC_SECRET`,
   `ATTACHMENT_FETCH_SECRET`, `SES_*`) — `Core.gs` and `Gmail.gs` read them
   automatically without re-syncing.
4. If using the Web App deployment, publish a **New version**.

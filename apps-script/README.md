# Apps Script bridge

This is the half of the system that runs **inside your Google account**. It is
the only part that talks to Google or holds Google credentials. It syncs Gmail
to your server every minute, performs queued actions (sending mail, labels,
...), and carries out the Drive, Docs, Sheets, Slides, Forms, Calendar, Tasks
and Contacts requests the server asks for.

| File | Purpose |
| --- | --- |
| `appsscript.json` | Manifest: advanced services (which enable the REST APIs) and OAuth scopes |
| `Setup.gs` | `setup()`: the one-time setup, and the `SETUP` block you fill in |
| `Core.gs` | Trigger, action journal and dispatcher, signed Web App bridge, relay, helpers |
| `Gmail.gs` | Gmail sync, drafts, actions, attachments |
| `Workspace.gs` | REST bridge for Drive, Docs, Sheets, Slides, Calendar, Tasks, People and Gmail settings |
| `Forms.gs` | Google Forms through `FormApp` |

Each release also ships all `.gs` files joined into one, **`gws-mcp.gs`**, so
setup is one paste. Apps Script runs every file of a project in one shared
scope, so one file and five files behave the same. Use one or the other, not
both: the same functions defined twice would conflict.

## Setup

The [Quick start](../README.md#3-connect-your-google-account) covers this; in
short:

1. Download `gws-mcp.gs` and `appsscript.json` from the
   [latest release](https://github.com/Danielw412/zero-auth-google-workspace-mcp/releases/latest).
2. [script.google.com](https://script.google.com) → **New project**. A
   standalone project is right; it is not tied to a Doc or Sheet. Sign in with
   the account you want to connect (check the avatar at the top right).
3. ⚙️ **Project Settings** → tick **Show "appsscript.json" manifest file in
   editor**. Replace the contents of `appsscript.json` with the downloaded
   manifest, and the contents of `Code.gs` with `gws-mcp.gs`.
4. On the server, run `gws-mcp-ctl apps-script https://<your-hostname>` and
   paste the `var SETUP = { ... };` block it prints over the empty one at the top
   of `Code.gs`.
5. **Ctrl+S**, choose **`setup`** in the function menu, **▶ Run**, and allow the
   permissions. *"Google hasn't verified this app"* appears because the script
   is yours, not a published app: **Advanced → Go to (project name) (unsafe) →
   Allow**.

`setup` saves the three values as Script Properties, then:

1. checks the server (`/healthz` and an authenticated ping),
2. calls each Google API once without changing anything and logs `OK` or why
   it failed (a failure only affects that service),
3. installs the one-minute trigger.

It ends with `Setup complete`. It is safe to run again at any time.

Under **Services** in the left sidebar you should see Gmail, Drive, Docs,
Sheets, Slides, Calendar, Tasks and People: the manifest turns these on, which
enables each REST API in the script's hidden Google Cloud project without a
Cloud Console visit. If one is missing, click **+** next to Services and add it.

## Fast mode (Web App)

Without a Web App, on-demand requests ride on the one-minute trigger. With
it, they take a few seconds.

1. **Deploy → New deployment →** ⚙️ **→ Web app**
   * **Execute as:** Me
   * **Who has access:** Anyone
2. **Deploy**, then copy the URL ending in `/exec`.
3. Open that URL in a private window: you should see JSON ending in
   `POST only`, not a sign-in page.
4. On the server: `gws-mcp-ctl webapp <the /exec URL>`.

Every request to the Web App must be signed with `BRIDGE_WEBAPP_SECRET`, carry
a fresh timestamp and a single-use nonce, and the server checks the script's
signed answer, so "Anyone" does not let anyone else use it. If **Anyone** is
not offered (some school domains disable it), skip fast mode.

## Updating

When release notes say the Apps Script changed:

1. Replace the contents of your script file with the new `gws-mcp.gs`. Leave
   its `SETUP` block empty: your settings are already stored in Script
   Properties. If the manifest changed, replace `appsscript.json` too.
2. Run `setup` once (it accepts any new permissions and checks everything).
3. If you use fast mode: **Deploy → Manage deployments → ✏️ Edit → Version:
   New version → Deploy**. The URL stays the same. Until you do, the Web App
   keeps running the old code.

Projects set up with separate files (`Core.gs`, `Gmail.gs`, ...) can either
paste each new file, or delete them all and switch to the single `gws-mcp.gs`.
The settings in Script Properties are kept either way.

## Helper functions

Choose one in the function menu, then **▶ Run**.

| Function | |
| --- | --- |
| `setup` | First-time setup and full check; safe to re-run |
| `showStatus` | Settings (without secrets), trigger, backoff, sync state |
| `testBackendConnectivity` | Check the server: health, secret, enabled services |
| `testWorkspaceApis` | Check each Google API (changes nothing) |
| `testGmailRead` | Log the headers of your newest messages (no bodies) |
| `testGmailSend` | Send one test email to yourself |
| `runFullSyncNow` | Run one sync now (up to about 5 minutes), ignoring backoff |
| `startBackfill` | Import older mail (`BACKFILL_DAYS`, default 365), continued by the trigger |
| `startAttachmentBackfill` | Fill in attachment details for older synced mail |
| `installTrigger` / `removeTrigger` | Resume / pause syncing; state is kept |
| `resetSyncState` | Forget the sync position (keeps unreported action results) |

## Script Properties

| Property | |
| --- | --- |
| `BACKEND_URL` | `https://<your-hostname>`, no path |
| `SYNC_SECRET` | From the server; lets the script push mail and poll for work |
| `BRIDGE_WEBAPP_SECRET` | From the server; signs Web App requests (legacy name: `ATTACHMENT_FETCH_SECRET`) |
| `INITIAL_SYNC_DAYS` | Days imported by the first sync (default 30) |
| `BACKFILL_DAYS` | Days imported by `startBackfill` (default 365) |
| `MAX_FETCH_PER_RUN` | Messages read per run (default 80) |
| `ACTIONS_PER_RUN` | Actions performed per run (default 5) |
| `SKIP_LABELS` | Labels not synced (default `DRAFT,SPAM,TRASH,CHAT`) |

Never put the server's `API_SECRET` here; it is for local tools only.

## How a run works

Every minute `syncTick`:

1. reports results of earlier actions whose report did not arrive,
2. polls the server (`POST /v1/actions/poll`) for queued actions and performs
   them, recording each in a journal so a lost response never repeats an action,
3. answers relayed on-demand requests (when there is no Web App),
4. runs each module's sync (Gmail: labels, history changes, drafts).

With a Web App, `doPost` additionally serves signed on-demand requests: Gmail
attachments (protocol v1) and generic Workspace calls (protocol v2).

The scopes and what each is used for are listed in
[docs/configuration.md](../docs/configuration.md#google-permissions).

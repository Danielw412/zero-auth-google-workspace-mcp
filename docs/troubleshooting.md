# Troubleshooting

Start with these two. They usually point at the problem:

```bash
gws-mcp-ctl status      # every line should say ok
gws-mcp-ctl logs        # the server log (Ctrl+C to stop)
```

In Apps Script, run **`showStatus`** to see the script's view (settings,
trigger, backoff, sync position), and open **Executions** in the left sidebar for
the log of every one-minute run.

## Installing

**`cannot reach your systemd user session`**
: Log in as the user directly (SSH or console). `su` and `sudo -u` do not start a
  user session. On a few minimal systems you may need `sudo loginctl enable-linger $USER`
  and a fresh login.

**`WARNING: lingering is off`**
: The service only runs while you are logged in. Fix with
  `sudo loginctl enable-linger $USER`.

**`gws-mcp-ctl: command not found`**
: `~/.local/bin` is not on your `PATH`. Add
  `export PATH="$HOME/.local/bin:$PATH"` to `~/.bashrc` and open a new shell.

**"PDF text extraction is not installed on the server"**
: Install the converters: `sudo apt install poppler-utils bubblewrap`.

## Running `setup` in Apps Script

**`BACKEND_URL and SYNC_SECRET are not set`**
: The `SETUP` block is still empty. Run `gws-mcp-ctl apps-script https://<host>` on
  the server, paste the block it prints over the one at the top of the file,
  save with Ctrl+S, and run `setup` again.

**`Backend health check failed (HTTP 502)` or `530`**
: Cloudflare cannot reach the server. Check `systemctl status cloudflared`
  and that the public hostname's service is `HTTP` `localhost:8766`.

**`HTTP 403` or an HTML page instead of JSON**
: A Cloudflare security feature blocks Google's servers: turn off Bot Fight
  Mode for the hostname and make sure Cloudflare Access is not in front of it
  ([public-url.md](public-url.md#cloudflare-settings-that-break-apps-script)).

**`HTTP 401` on the authenticated ping**
: `SYNC_SECRET` in Apps Script does not match the server. Print the block again
  with `gws-mcp-ctl apps-script`, paste it, and rerun `setup`.

**`unexpected redirect`**
: Something in front of the server redirects (Cloudflare Access, a redirect
  rule, a proxy adding a path). The URL must reach `gws-mcp` directly.

**`drive: FAILED ...` (or another service) in step 2**
: That Google API is not available to your account, often because an admin
  turned the product off. Only that service is affected; remove it from
  `ENABLED_SERVICES` if you do not need it. If several fail with
  "has not been used in project", check that `appsscript.json` was pasted
  completely, then run `setup` again.

**No permission prompt, or "This app is blocked"**
: Your Workspace admin does not allow Apps Script projects to use these
  permissions. Ask the admin; there is no way around it.

## After setup

**No mail appears**
: The first sync imports the last 30 days and starts within a minute; large
  mailboxes take a few runs. Check `mailbox_status` from your assistant, or
  `showStatus` and **Executions** in Apps Script. Older mail: run `startBackfill`.

**Drive, Docs or attachment tools time out**
: Without fast mode, those requests wait for the next one-minute run, and the
  tool asks the model to try again (writes are never performed twice). Enable
  [fast mode](../README.md#optional-fast-mode), or just retry.

**Fast mode: `gws-mcp-ctl webapp` says the Web App did not answer as expected**
: Open the `/exec` URL in a private browser window. You should see JSON saying
  `POST only`. A Google sign-in page means **Who has access** is not
  **Anyone**; redeploy. If your account does not offer "Anyone", use relay mode
  (no Web App).

**Fast mode stopped working after updating the script**
: Publish a new Web App version: **Deploy → Manage deployments → ✏️ Edit →
  Version: New version → Deploy**. The URL stays the same.

**The client does not see new tools or settings**
: Restart or reconnect the MCP client (in ChatGPT, click **Refresh** on the
  connector).

**An email was sent by mistake**
: Within the cancel window (60 s by default), ask the assistant to cancel it,
  or use `list_outgoing` and `cancel_email`.

## Apps Script quotas

Google limits how long an account's triggers may run per day; see
[Apps Script quotas](https://developers.google.com/apps-script/guides/services/quotas).
Workspace accounts have much more than personal Gmail accounts. If
**Executions** show *"Service using too much computer time"* or similar quota
errors, the script backs off and continues the next day. To use less:

* lower `MAX_FETCH_PER_RUN` (Script Property),
* use fast mode, so on-demand requests do not wait inside trigger runs,
* or remove services you do not use.

## Starting over

* **Apps Script side:** run `resetSyncState` (keeps settings, forgets the sync
  position), or `removeTrigger` to pause.
* **Server side:** stop the service, move the database away, start it again:
  ```bash
  systemctl --user stop gws-mcp
  mv ~/.local/state/gws-mcp/workspace.db ~/workspace.db.old   # also -wal and -shm if present
  systemctl --user start gws-mcp
  ```
  Then run `resetSyncState` and `runFullSyncNow` in Apps Script.

Still stuck? [Open an issue](https://github.com/Danielw412/zero-auth-google-workspace-mcp/issues)
with the output of `gws-mcp-ctl status` and the relevant log lines (remove
email addresses and secrets first).

# Development

## Running from a git checkout

Instead of the release installer you can build and install from source.

Requirements: Go 1.22 or newer, `gcc` (cgo for SQLite), `make`, `curl`, and
Node.js 18+ for the Apps Script tests. Optional: `poppler-utils` and
`bubblewrap` for PDF conversion.

```bash
git clone https://github.com/Danielw412/zero-auth-google-workspace-mcp.git
cd zero-auth-google-workspace-mcp
make test       # Go tests and Apps Script tests
make install    # build, install ~/.local/bin/gws-mcp and gws-mcp-ctl, (re)start the service
```

`make install` runs `deploy/install-backend.sh`, which is safe to re-run. From
there, setup continues exactly as in the [Quick start](../README.md#quick-start)
from step 2. For Apps Script, either paste the single file from
`scripts/bundle-apps-script.sh /tmp/out`, or create one script file per
`apps-script/*.gs` file (file order does not matter), or push the folder with
[clasp](https://github.com/google/clasp).

To update: `git pull && make install`.

## Make targets

| Target | |
| --- | --- |
| `make build` | Build `backend/bin/gws-mcp` (dynamically linked) |
| `make test` | `test-go` and `test-apps-script` |
| `make test-go` | Go unit, HTTP and MCP tests across all packages |
| `make test-apps-script` | `apps-script/*.gs` under Node with fake Google APIs, end-to-end against a real `gws-mcp` (`VERBOSE=1` for logs) |
| `make docs` | Regenerate `docs/tools.md` from the binary |
| `make dist` | Static release archive in `dist/` (`VERSION=v1.2.3`, `ARCH=amd64` or `arm64`, `CC=` for cross builds) |
| `make clean` | Remove build output |

Build tags: `sqlite_fts5` is required (full-text search). Release builds add
`sqlite_omit_load_extension netgo osusergo` and link statically, so the binary
runs on any Linux of that architecture.

## Tests

The Apps Script tests in `tests/apps-script/` load the real `.gs` files into a
Node VM with fakes for `UrlFetchApp`, `GmailApp`, `PropertiesService`,
`FormApp` and the Google REST APIs (`fake-google.js`). The Gmail and Workspace
end-to-end tests start a real `gws-mcp` binary and drive it through MCP, with
Apps Script talking to it over HTTP, including the signed Web App path.

`setup-gs.test.js` also builds the single-file bundle and runs `setup()` from it.

## Releasing

Releases are built by [`.github/workflows/release.yml`](../.github/workflows/release.yml),
which also runs the tests and both builds on every push and pull request.

1. Set `VERSION` in `apps-script/Core.gs` (for example `2.3.0`).
2. Add a `## [2.3.0] - YYYY-MM-DD` section at the top of `CHANGELOG.md`. Say
   whether users need to paste a new `gws-mcp.gs` or publish a new Web App
   version.
3. Commit, push to `main`, wait for the build to pass.
4. Tag and push the tag:
   ```bash
   git tag v2.3.0 && git push origin v2.3.0
   ```

The workflow checks that the tag, `Core.gs` and the changelog agree, runs the
tests, builds static amd64 and arm64 binaries (arm64 is cross-compiled and
smoke-tested under qemu), and publishes a GitHub Release with:

| Asset | |
| --- | --- |
| `gws-mcp-vX.Y.Z-linux-amd64.tar.gz`, `…-arm64.tar.gz` | Binary, `deploy/`, `docs/`, bundled Apps Script |
| `install.sh` | The installer (`releases/latest/download/install.sh`) |
| `gws-mcp.gs`, `appsscript.json` | Apps Script files for the browser |
| `SHA256SUMS` | Checksums; `install.sh` verifies the archive against it |

## Adding a Google service

See [adding-a-service.md](adding-a-service.md). Most services need no Apps
Script changes.

## Upgrading from `school-email-sync`

Older installations ran as `school-email-sync`. `make install` (and the
release installer) migrate automatically:

* `~/.config/school-email-sync/backend.env` is copied to
  `~/.config/gws-mcp/backend.env`. Legacy settings (`ATTACHMENT_FETCH_URL`,
  `ATTACHMENT_FETCH_SECRET`, `MCP_ALLOW_SEND`) keep working.
* `school-email-sync.service` is stopped and disabled, and `mail.db` is copied
  to `~/.local/state/gws-mcp/workspace.db` and migrated in place. The old file
  is left as a backup.
* `install-cloudflared.sh` copies the old `/etc/cloudflared/school-email-sync.env`
  token to `/etc/cloudflared/gws-mcp.env` the next time it runs.
* HTTP routes, tool names and Script Properties are unchanged. In Apps Script,
  replace the old `Code.gs` with `gws-mcp.gs` (or split it into the
  `apps-script/*.gs` files), paste the new `appsscript.json`, run `setup` to
  accept the new permissions, and publish a new Web App version if you use one.
* An older `backend.env` with `ENABLED_SERVICES=gmail` keeps only Gmail until
  you change it to `all`.
* Re-run `gws-mcp-ctl chatgpt` (it reuses your tunnel ID and key) and click
  **Refresh** on the connector in ChatGPT.

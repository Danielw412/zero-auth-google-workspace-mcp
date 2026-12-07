# Changelog

All notable changes to this project. Versions follow the Apps Script
`VERSION` in `apps-script/Core.gs`; the server and script of one release belong
together.

## [2.2.0] - 2026-12-06

First public release, under the MIT license.

### Added

- Prebuilt static Linux binaries (amd64, arm64) on GitHub Releases, with a
  one-line installer: `curl -fsSL …/releases/latest/download/install.sh | bash`.
- `gws-mcp-ctl` helper: `apps-script` prints the exact settings to paste into
  Apps Script, `webapp` turns on fast mode, `cloudflared` connects a Cloudflare
  Tunnel, `clients` shows MCP client configuration, plus `status`, `set`,
  `logs`, `backup` and `update`.
- `setup()` in Apps Script (`Setup.gs`): stores the settings, checks the server
  and every Google API, and installs the trigger in one run.
- Single-file Apps Script (`gws-mcp.gs`) attached to each release.
- New documentation: public URL options, MCP clients, configuration,
  troubleshooting, architecture, development.

### Changed

- `install-cloudflared.sh` works with any tunnel and stores the token in
  `/etc/cloudflared/gws-mcp.env` (an existing `school-email-sync.env` is copied
  over). It no longer needs Python.
- `smoke-test.sh` skips the Cloudflare checks when another proxy is used.
- New installations get a `BRIDGE_WEBAPP_SECRET` up front.

### Upgrading from an earlier version

Server: `git pull && make install`, or switch to the release installer.
Apps Script: optional. To get `setup()`, add `Setup.gs` (or switch to the
single `gws-mcp.gs`, deleting the separate files). If you use the Web App,
publish a new version afterwards.

## Earlier versions

Before the first public release, the project was developed as
`school-email-sync`:

- Google Workspace services: Drive, Docs, Sheets, Slides, Forms, Calendar,
  Tasks and Contacts through the Apps Script REST bridge (110 tools),
  `TOOL_TIER`, `ENABLED_SERVICES`; renamed to `gws-mcp` with automatic
  migration (Apps Script 2.1.0).
- Mailbox changes, labels, forwarding, scheduled send, drafts and search
  exclusions.
- Attachments.
- Gmail sync and search over MCP.

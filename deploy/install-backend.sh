#!/usr/bin/env bash
# Installs or updates the gws-mcp backend as a systemd user service. No root needed.
#
#   make install            (builds first, then runs this script)
#   BIN_SRC=path/to/gws-mcp deploy/install-backend.sh   (used by install.sh for release builds)
#
# Safe to re-run:
#   - the binary is replaced atomically,
#   - if upgrading from a legacy school-email-sync install (~/.config/school-email-sync),
#     existing secrets and mail.db are migrated automatically into ~/.config/gws-mcp
#     and ~/.local/state/gws-mcp (stopping the old unit first so SQLite is consistent),
#   - otherwise secrets are generated once on first install,
#   - and gws-mcp.service is enabled and restarted at the end.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NAME=gws-mcp
LEGACY=school-email-sync
BIN_SRC="${BIN_SRC:-$REPO/backend/bin/$NAME}"
BIN_DST="$HOME/.local/bin/$NAME"
CONF_DIR="$HOME/.config/$NAME"
ENV_FILE="$CONF_DIR/backend.env"
LEGACY_CONF="$HOME/.config/$LEGACY/backend.env"
STATE_ROOT="${XDG_STATE_HOME:-$HOME/.local/state}"
STATE_DIR="$STATE_ROOT/$NAME"
LEGACY_STATE="$STATE_ROOT/$LEGACY"
UNIT_DIR="$HOME/.config/systemd/user"
UNIT="$NAME.service"

if [[ $EUID -eq 0 ]]; then
  echo "Run this as your normal user, not root." >&2
  exit 1
fi
if [[ ! -x $BIN_SRC ]]; then
  echo "Missing $BIN_SRC; run 'make build' first." >&2
  exit 1
fi

# 1. Binary.
install -d -m 0755 "$HOME/.local/bin"
install -m 0755 "$BIN_SRC" "$BIN_DST.new"
mv -f "$BIN_DST.new" "$BIN_DST"
echo "installed $BIN_DST ($("$BIN_DST" version))"

# 2. Configuration & optional one-time migration from legacy school-email-sync.
install -d -m 0700 "$CONF_DIR"
if [[ -L $STATE_DIR ]]; then
  echo "$STATE_DIR is a symlink to $(readlink -f "$STATE_DIR"); stop the service and move the database first." >&2
  exit 1
fi
install -d -m 0700 "$STATE_DIR"

if [[ ! -f $ENV_FILE && -f $LEGACY_CONF ]]; then
  echo "migrating configuration from $LEGACY_CONF -> $ENV_FILE"
  install -m 0600 "$LEGACY_CONF" "$ENV_FILE"
fi

if [[ ! -f "$STATE_DIR/workspace.db" && ! -f "$STATE_DIR/mail.db" && -f "$LEGACY_STATE/mail.db" ]]; then
  if systemctl --user is-active "$LEGACY.service" >/dev/null 2>&1; then
    echo "stopping legacy $LEGACY.service before migrating database ..."
    systemctl --user stop "$LEGACY.service"
    systemctl --user disable "$LEGACY.service" >/dev/null 2>&1 || true
  fi
  echo "migrating database from $LEGACY_STATE/mail.db -> $STATE_DIR/workspace.db"
  cp -a "$LEGACY_STATE/mail.db" "$STATE_DIR/workspace.db"
  [[ -f "$LEGACY_STATE/mail.db-wal" ]] && cp -a "$LEGACY_STATE/mail.db-wal" "$STATE_DIR/workspace.db-wal"
  [[ -f "$LEGACY_STATE/mail.db-shm" ]] && cp -a "$LEGACY_STATE/mail.db-shm" "$STATE_DIR/workspace.db-shm"
  chmod 600 "$STATE_DIR"/workspace.db* 2>/dev/null || true
fi

if [[ ! -f $ENV_FILE ]]; then
  (
    umask 077
    {
      echo "# Zero-Auth Google Workspace MCP backend settings (see .env.example in the repository)."
      echo "# SYNC_SECRET goes into the Apps Script Script Property of the same name."
      echo "SYNC_SECRET=$("$BIN_DST" gen-secret)"
      echo "# For local tools only (search, queueing actions). Never give this to Apps Script."
      echo "API_SECRET=$("$BIN_DST" gen-secret)"
      echo "# Shared with the Apps Script Web App (optional fast bridge). Must differ from the others."
      echo "BRIDGE_WEBAPP_SECRET=$("$BIN_DST" gen-secret)"
      echo "LISTEN_ADDR=127.0.0.1:8766"
      echo "# Workspace services to enable: all, or a list such as gmail,drive,docs,calendar"
      echo "ENABLED_SERVICES=all"
    } >"$ENV_FILE.tmp"
    mv -f "$ENV_FILE.tmp" "$ENV_FILE"
  )
  echo "created $ENV_FILE with new random secrets"
fi
chmod 600 "$ENV_FILE"

# Helper command (gws-mcp-ctl status, apps-script, webapp, ...).
ln -sfn "$REPO/deploy/gws-mcp-ctl" "$HOME/.local/bin/gws-mcp-ctl"

# 3. systemd user unit.
install -d -m 0755 "$UNIT_DIR"
sed "s|@REPO@|$REPO|g" "$REPO/deploy/$UNIT" >"$UNIT_DIR/$UNIT.tmp"
mv -f "$UNIT_DIR/$UNIT.tmp" "$UNIT_DIR/$UNIT"
systemctl --user daemon-reload
systemctl --user enable "$UNIT" >/dev/null
systemctl --user restart "$UNIT"

if [[ "$(loginctl show-user "$USER" -p Linger --value 2>/dev/null)" != "yes" ]]; then
  # Often allowed without sudo for your own user; otherwise print the fix.
  loginctl --no-ask-password enable-linger "$USER" >/dev/null 2>&1 || true
fi
if [[ "$(loginctl show-user "$USER" -p Linger --value 2>/dev/null)" != "yes" ]]; then
  echo "WARNING: lingering is off, so the service will not start at boot until you log in." >&2
  echo "         Fix with: sudo loginctl enable-linger $USER" >&2
fi

# Attachment / file conversion (optional tools).
command -v pdftotext >/dev/null && command -v pdftoppm >/dev/null ||
  echo "NOTE: install poppler-utils for PDF text conversion (sudo apt install poppler-utils)." >&2
command -v bwrap >/dev/null ||
  echo "NOTE: install bubblewrap so PDF converters run sandboxed (sudo apt install bubblewrap)." >&2

# 4. Wait for the health check.
addr="$(sed -n 's/^LISTEN_ADDR=//p' "$ENV_FILE" | tail -n1)"
addr="${addr:-127.0.0.1:8766}"
if curl -fs --retry 20 --retry-delay 1 --retry-connrefused --max-time 2 "http://$addr/healthz" >/dev/null; then
  echo "$UNIT is running and healthy on http://$addr"
else
  echo "$UNIT did not become healthy; recent log:" >&2
  journalctl --user -u "$UNIT" -n 30 --no-pager >&2 || true
  exit 1
fi

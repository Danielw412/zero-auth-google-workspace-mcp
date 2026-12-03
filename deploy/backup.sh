#!/usr/bin/env bash
# Writes a consistent, compressed snapshot of the workspace database while the
# service keeps running, and keeps the newest $KEEP snapshots (default 14).
#
#   deploy/backup.sh [DEST_DIR]        default DEST_DIR: ~/backups/gws-mcp
set -euo pipefail

DEST="${1:-$HOME/backups/gws-mcp}"
KEEP="${KEEP:-14}"
STATE_ROOT="${XDG_STATE_HOME:-$HOME/.local/state}"
if [[ -n ${DB_PATH:-} ]]; then
  DB="$DB_PATH"
elif [[ -f "$STATE_ROOT/gws-mcp/workspace.db" ]]; then
  DB="$STATE_ROOT/gws-mcp/workspace.db"
elif [[ -f "$STATE_ROOT/gws-mcp/mail.db" ]]; then
  DB="$STATE_ROOT/gws-mcp/mail.db"
else
  DB="$STATE_ROOT/school-email-sync/mail.db"
fi

umask 077
install -d -m 0700 "$DEST"
snapshot="$DEST/workspace-$(date +%Y%m%d-%H%M%S).db"
"$HOME/.local/bin/gws-mcp" backup -db "$DB" "$snapshot"
gzip -6 "$snapshot"
echo "wrote $snapshot.gz ($(du -h "$snapshot.gz" | cut -f1))"

# Prune old snapshots.
ls -1t "$DEST"/workspace-*.db.gz "$DEST"/mail-*.db.gz 2>/dev/null | tail -n +"$((KEEP + 1))" | xargs -r rm -f --

#!/usr/bin/env bash
# Joins apps-script/*.gs into one file, so setting up Apps Script is one paste
# instead of five. Apps Script runs every .gs file of a project in one global
# scope, so the single file behaves exactly like the separate ones.
#
#   scripts/bundle-apps-script.sh OUT_DIR
#
# Writes OUT_DIR/gws-mcp.gs and OUT_DIR/appsscript.json.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:?usage: $0 OUT_DIR}"
SRC="$REPO/apps-script"
# Setup.gs comes first so its SETUP block is at the top of the pasted file.
FILES=(Setup.gs Core.gs Gmail.gs Workspace.gs Forms.gs)

version="$(sed -n "s/^var VERSION = '\([^']*\)';.*/\1/p" "$SRC/Core.gs")"
[[ -n $version ]] || { echo "could not read VERSION from $SRC/Core.gs" >&2; exit 1; }
for f in "$SRC"/*.gs; do
  case " ${FILES[*]} " in *" $(basename "$f") "*) ;; *) echo "$f is not listed in FILES in $0" >&2; exit 1 ;; esac
done

mkdir -p "$OUT"
{
  echo "// Zero-Auth Google Workspace MCP, Apps Script bridge $version (single-file build)."
  echo "// Generated from apps-script/{$(IFS=,; echo "${FILES[*]}")} by scripts/bundle-apps-script.sh."
  echo "// Paste this whole file into one script file of your Apps Script project."
  for f in "${FILES[@]}"; do
    echo
    echo "// ==== $f ===================================================================="
    echo
    cat "$SRC/$f"
  done
} >"$OUT/gws-mcp.gs.tmp"
mv -f "$OUT/gws-mcp.gs.tmp" "$OUT/gws-mcp.gs"
cp "$SRC/appsscript.json" "$OUT/appsscript.json"
echo "wrote $OUT/gws-mcp.gs ($version) and $OUT/appsscript.json"

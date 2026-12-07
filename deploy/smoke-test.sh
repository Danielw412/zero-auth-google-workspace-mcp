#!/usr/bin/env bash
# Non-destructive checks of a running gws-mcp deployment. Writes nothing to the DB.
#
#   deploy/smoke-test.sh https://your-hostname
#   gws-mcp-ctl status                  (same, with the URL saved by `gws-mcp-ctl apps-script`)
set -uo pipefail

PUBLIC="${1:-${PUBLIC_URL:-}}"
PUBLIC="${PUBLIC%/}"

SERVICE=gws-mcp
CHATGPT_SERVICE=gws-mcp-chatgpt
ENV_FILE="$HOME/.config/gws-mcp/backend.env"
if [[ ! -r $ENV_FILE && -r "$HOME/.config/school-email-sync/backend.env" ]]; then
  SERVICE=school-email-sync
  CHATGPT_SERVICE=school-email-sync-chatgpt
  ENV_FILE="$HOME/.config/school-email-sync/backend.env"
fi

pass=0
fail=0

ok() { echo "  ok    $*"; pass=$((pass + 1)); }
bad() { echo "  FAIL  $*"; fail=$((fail + 1)); }
check() { # check "description" expected actual
  if [[ $2 == "$3" ]]; then ok "$1"; else bad "$1 (expected $2, got $3)"; fi
}
setting() { sed -n "s/^$1=//p" "$ENV_FILE" | tail -n1; }

status() {
  local url=$1 auth=${2:-}
  shift 2 || shift $#
  printf '%s\n' "$auth" | curl -s -o /dev/null -w '%{http_code}' --max-time 20 ${DOH_URL:+--doh-url "$DOH_URL"} -H @- "$@" "$url"
}

[[ -r $ENV_FILE ]] || { echo "Cannot read $ENV_FILE" >&2; exit 1; }
SYNC="Authorization: Bearer $(setting SYNC_SECRET)"
API="Authorization: Bearer $(setting API_SECRET)"
LOCAL="http://$(setting LISTEN_ADDR)"
[[ $LOCAL == "http://" ]] && LOCAL="http://127.0.0.1:8766"

echo "Local ($SERVICE)"
check "backend service enabled" enabled "$(systemctl --user is-enabled "$SERVICE" 2>/dev/null)"
check "backend service active" active "$(systemctl --user is-active "$SERVICE" 2>/dev/null)"
listen="$(ss -Htln "sport = :${LOCAL##*:}" | awk '{print $4}' | sort -u | tr '\n' ' ')"
check "backend listens on loopback only" "${LOCAL#http://} " "$listen"
check "local /healthz" 200 "$(status "$LOCAL/healthz" '')"
if systemctl cat cloudflared.service >/dev/null 2>&1; then
  check "cloudflared service enabled" enabled "$(systemctl is-enabled cloudflared 2>/dev/null)"
  check "cloudflared service active" active "$(systemctl is-active cloudflared 2>/dev/null)"
  check "cloudflared /ready (tunnel connected)" 200 "$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 http://127.0.0.1:20241/ready)"
else
  echo "  cloudflared not installed (fine if another HTTPS proxy publishes the backend)"
fi

echo "MCP"
MCP_ADDR="$(setting MCP_LISTEN_ADDR)"
MCP_ADDR="${MCP_ADDR:-127.0.0.1:8767}"
MCP_NAME="$(setting MCP_SERVER_NAME)"
MCP_NAME="${MCP_NAME:-gws-mcp}"
if [[ $MCP_ADDR == off ]]; then
  echo "  skipped (MCP_LISTEN_ADDR=off)"
else
  mlisten="$(ss -Htln "sport = :${MCP_ADDR##*:}" | awk '{print $4}' | sort -u | tr '\n' ' ')"
  check "MCP endpoint listens on loopback only" "$MCP_ADDR " "$mlisten"
  init="$(curl -s --max-time 5 -H 'Content-Type: application/json' "http://$MCP_ADDR/mcp" \
    -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"smoke-test","version":"1"}}}')"
  check "MCP initialize answers as $MCP_NAME" yes "$(grep -q "\"name\":\"$MCP_NAME\"" <<<"$init" && echo yes || echo no)"
  check "MCP refuses a foreign Host (DNS rebinding)" 403 "$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 \
    -H 'Host: evil.example' -H 'Content-Type: application/json' -d '{}' "http://$MCP_ADDR/mcp")"
  tools="$(curl -s --max-time 5 -H 'Content-Type: application/json' "http://$MCP_ADDR/mcp" \
    -d '{"jsonrpc":"2.0","id":2,"method":"tools/list"}')"
  check "MCP offers get_attachment" yes "$(grep -q '"name":"get_attachment"' <<<"$tools" && echo yes || echo no)"
  svcs="$(setting ENABLED_SERVICES)"
  if [[ -z $svcs || $svcs == all || $svcs == *drive* ]]; then
    check "MCP offers search_drive_files" yes "$(grep -q '"name":"search_drive_files"' <<<"$tools" && echo yes || echo no)"
    if [[ -n "$(setting BRIDGE_WEBAPP_URL)$(setting ATTACHMENT_FETCH_URL)" ]]; then
      # One live read through the web app and Workspace.gs (changes nothing).
      live="$(curl -s --max-time 60 -H 'Content-Type: application/json' "http://$MCP_ADDR/mcp" \
        -d '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_drive_items","arguments":{"folder_id":"root","page_size":1}}}')"
      check "Drive answers through Apps Script (Workspace.gs)" yes "$(grep -q '"isError":false' <<<"$live" && echo yes || echo no)"
    fi
  fi
  if systemctl --user cat "$CHATGPT_SERVICE" >/dev/null 2>&1; then
    check "ChatGPT tunnel service enabled" enabled "$(systemctl --user is-enabled "$CHATGPT_SERVICE" 2>/dev/null)"
    check "ChatGPT tunnel service active" active "$(systemctl --user is-active "$CHATGPT_SERVICE" 2>/dev/null)"
    check "ChatGPT tunnel ready" 200 "$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 http://127.0.0.1:8081/readyz)"
  else
    echo "  ChatGPT tunnel not installed yet (deploy/install-chatgpt-tunnel.sh)"
  fi
fi

echo "Bridge & File Conversion"
command -v pdftotext >/dev/null && ok "pdftotext installed (PDF text)" || bad "pdftotext missing: sudo apt install poppler-utils"
command -v bwrap >/dev/null && ok "bwrap installed (converter sandbox)" || bad "bwrap missing: sudo apt install bubblewrap"
FETCH_URL="$(setting BRIDGE_WEBAPP_URL)"
[[ -z $FETCH_URL ]] && FETCH_URL="$(setting ATTACHMENT_FETCH_URL)"
if [[ -z $FETCH_URL ]]; then
  echo "  BRIDGE_WEBAPP_URL not set: on-demand requests are relayed through the sync trigger"
else
  page="$(curl -sL --max-time 20 ${DOH_URL:+--doh-url "$DOH_URL"} "$FETCH_URL")"
  check "Apps Script web app reachable without sign-in" yes "$(grep -qE 'bridge endpoint|attachment endpoint' <<<"$page" && echo yes || echo no)"
fi

if [[ -z $PUBLIC ]]; then
  echo "Public checks skipped (run 'gws-mcp-ctl apps-script https://your-hostname' once, or pass the URL)"
else
  echo "Public ($PUBLIC)"
  check "GET /healthz" 200 "$(status "$PUBLIC/healthz" '')"
  check "no credentials -> 401" 401 "$(status "$PUBLIC/v1/sync/ping" '')"
  check "wrong secret -> 401" 401 "$(status "$PUBLIC/v1/sync/ping" 'Authorization: Bearer not-the-secret-not-the-secret-0000')"
  check "Apps Script secret accepted" 200 "$(status "$PUBLIC/v1/sync/ping" "$SYNC")"
  check "read-only sync call" 200 "$(status "$PUBLIC/v1/sync/known" "$SYNC" -X POST -H 'Content-Type: application/json' --data '{"ids":[]}')"
  check "client API refused remotely (search)" 403 "$(status "$PUBLIC/v1/messages" "$API")"
  check "client API refused remotely (send)" 403 "$(status "$PUBLIC/v1/actions" "$API" -X POST -H 'Content-Type: application/json' \
    --data '{"type":"send","to":["nobody@example.org"],"subject":"x","body":"x"}')"
  check "malformed payload -> 400" 400 "$(status "$PUBLIC/v1/sync/messages" "$SYNC" -X POST -H 'Content-Type: application/json' --data '{"messages":')"
  check "attachment relay needs the Apps Script secret" 401 "$(status "$PUBLIC/v1/attachments/relay/att_x" '' -X POST -H 'Content-Type: application/json' --data '{}')"
  check "rpc relay needs the Apps Script secret" 401 "$(status "$PUBLIC/v1/rpc/relay/rpc_x" '' -X POST -H 'Content-Type: application/json' --data '{}')"
  check "MCP endpoint not exposed publicly" 404 "$(status "$PUBLIC/mcp" '' -X POST -H 'Content-Type: application/json' --data '{"jsonrpc":"2.0","id":1,"method":"ping"}')"
fi

echo "$pass passed, $fail failed"
[[ $fail -eq 0 ]]

#!/usr/bin/env bash
# Connects the gws-mcp MCP endpoint to ChatGPT through an OpenAI Secure MCP
# Tunnel, as a systemd user service. No root needed. Safe to re-run.
#
#   deploy/install-chatgpt-tunnel.sh --tunnel-id tunnel_XXXX              asks for the key (hidden)
#   deploy/install-chatgpt-tunnel.sh --tunnel-id tunnel_XXXX --key-from ~/.config/school-email-sync/chatgpt-tunnel.env
#   deploy/install-chatgpt-tunnel.sh --tunnel-id tunnel_XXXX --key-from-env   uses $CONTROL_PLANE_API_KEY
#   deploy/install-chatgpt-tunnel.sh --profile gws-mcp --new-key ...
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TC="${TUNNEL_CLIENT:-/usr/local/bin/tunnel-client}"
PROFILE="${PROFILE:-gws-mcp}"
UNIT=gws-mcp-chatgpt.service
CONF_DIR="$HOME/.config/gws-mcp"
KEY_FILE="$CONF_DIR/chatgpt-tunnel.env"
LEGACY_KEY="$HOME/.config/school-email-sync/chatgpt-tunnel.env"
HEALTH_ADDR="${HEALTH_ADDR:-127.0.0.1:8081}"

tunnel_id=""
key_from=""
key_from_env=""
new_key=""
while [[ $# -gt 0 ]]; do
  case $1 in
    --tunnel-id) tunnel_id=${2:-}; shift 2 ;;
    --profile) PROFILE=${2:-}; shift 2 ;;
    --key-from) key_from=${2:-}; shift 2 ;;
    --key-from-env) key_from_env=1; shift ;;
    --new-key) new_key=1; shift ;;
    -h | --help) sed -n '2,10p' "$0"; exit 0 ;;
    *) echo "unknown option: $1 (see --help)" >&2; exit 2 ;;
  esac
done

if [[ $EUID -eq 0 ]]; then
  echo "Run this as your normal user, not root." >&2
  exit 1
fi
if [[ ! -x $TC ]]; then
  echo "tunnel-client not found at $TC" >&2
  exit 1
fi
existing_id="$(sed -n 's/^ *tunnel_id: *"\{0,1\}\([^"]*\)"\{0,1\}$/\1/p' "$HOME/.config/tunnel-client/$PROFILE.yaml" 2>/dev/null || true)"
if [[ -z $existing_id && -f "$HOME/.config/tunnel-client/school-gmail.yaml" ]]; then
  existing_id="$(sed -n 's/^ *tunnel_id: *"\{0,1\}\([^"]*\)"\{0,1\}$/\1/p' "$HOME/.config/tunnel-client/school-gmail.yaml" 2>/dev/null || true)"
fi
tunnel_id="${tunnel_id:-$existing_id}"
if [[ ! $tunnel_id =~ ^tunnel_[A-Za-z0-9]{8,64}$ ]]; then
  echo "Pass --tunnel-id tunnel_... (create one at https://platform.openai.com/settings/organization/tunnels)." >&2
  exit 2
fi

mcp_addr="$(sed -n 's/^MCP_LISTEN_ADDR=//p' "$CONF_DIR/backend.env" 2>/dev/null | tail -n1 || true)"
mcp_addr="${mcp_addr:-127.0.0.1:8767}"
if [[ $mcp_addr == off ]]; then
  echo "MCP_LISTEN_ADDR=off in $CONF_DIR/backend.env; remove it first." >&2
  exit 1
fi
mcp_url="http://$mcp_addr/mcp"
if ! curl -fsS --max-time 5 -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"ping"}' "$mcp_url" >/dev/null; then
  echo "The MCP endpoint $mcp_url is not answering; run 'make install' first." >&2
  exit 1
fi

# 1. Runtime API key: stored once, never printed.
install -d -m 0700 "$CONF_DIR"
if [[ ! -s $KEY_FILE && -s $LEGACY_KEY && -z $new_key && -z $key_from && -z $key_from_env ]]; then
  install -m 0600 "$LEGACY_KEY" "$KEY_FILE"
  echo "Migrated runtime key from $LEGACY_KEY -> $KEY_FILE (0600)."
fi
if [[ -s $KEY_FILE && -z $new_key ]]; then
  echo "Using the key already stored in $KEY_FILE (pass --new-key to replace it)."
else
  if [[ -n $key_from ]]; then
    key="$(sed -n 's/^CONTROL_PLANE_API_KEY=//p' "$key_from" | tail -n1)"
  elif [[ -n $key_from_env ]]; then
    key="${CONTROL_PLANE_API_KEY:-}"
  elif [[ -t 0 ]]; then
    read -rsp "Paste the OpenAI runtime API key (Tunnels Read + Use; input is hidden): " key
    echo
  else
    read -r key
  fi
  key="${key%\"}"
  key="${key#\"}"
  key="$(tr -d '[:space:]' <<<"$key")"
  if [[ -z $key ]]; then
    echo "No key given." >&2
    exit 1
  fi
  if [[ $key == sk-admin-* ]]; then
    echo "That is an admin key. The long-running tunnel needs a runtime key (Tunnels Read + Use), not an admin key." >&2
    exit 1
  fi
  (
    umask 077
    printf 'CONTROL_PLANE_API_KEY=%s\n' "$key" >"$KEY_FILE.tmp"
    mv -f "$KEY_FILE.tmp" "$KEY_FILE"
  )
  unset key
  chmod 600 "$KEY_FILE"
  echo "Stored the runtime key in $KEY_FILE (0600)."
fi

# 2. Profile.
"$TC" init --sample sample_mcp_remote_no_auth --profile "$PROFILE" --tunnel-id "$tunnel_id" \
  --mcp-server-url "$mcp_url" --health-listen-addr "$HEALTH_ADDR" --force >/dev/null
echo "Wrote profile ~/.config/tunnel-client/$PROFILE.yaml (tunnel $tunnel_id -> $mcp_url)."

# 3. Preflight.
echo "Running tunnel-client doctor ..."
if ! (set -a && . "$KEY_FILE" && set +a && "$TC" doctor --profile "$PROFILE" --explain); then
  echo "doctor reported problems (above). The service is installed anyway and keeps retrying." >&2
fi

# 4. Stop legacy tunnel unit if active to avoid health port clash.
if systemctl --user is-active school-email-sync-chatgpt.service >/dev/null 2>&1; then
  systemctl --user stop school-email-sync-chatgpt.service
  systemctl --user disable school-email-sync-chatgpt.service >/dev/null 2>&1 || true
fi

unit_dir="$HOME/.config/systemd/user"
install -d -m 0755 "$unit_dir"
sed -e "s|@REPO@|$REPO|g" -e "s|@PROFILE@|$PROFILE|g" "$REPO/deploy/$UNIT" >"$unit_dir/$UNIT.tmp"
mv -f "$unit_dir/$UNIT.tmp" "$unit_dir/$UNIT"
systemctl --user daemon-reload
systemctl --user enable "$UNIT" >/dev/null
systemctl --user restart "$UNIT"

# 5. Readiness.
if curl -fs --retry 30 --retry-delay 1 --retry-all-errors --max-time 2 "http://$HEALTH_ADDR/readyz" >/dev/null; then
  echo "$UNIT is running and the tunnel is ready (status page: http://$HEALTH_ADDR/ui)."
else
  echo "$UNIT did not become ready; recent log:" >&2
  journalctl --user -u "$UNIT" -n 30 --no-pager -o cat >&2 || true
  exit 1
fi

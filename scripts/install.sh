#!/usr/bin/env bash
# Installs or updates gws-mcp (Zero-Auth Google Workspace MCP) from GitHub
# Releases as a systemd user service. No root needed.
#
#   curl -fsSL https://github.com/Danielw412/zero-auth-google-workspace-mcp/releases/latest/download/install.sh | bash
#
# Environment:
#   GWS_MCP_VERSION=v2.2.0   install that release instead of the latest
#
# Files: the release goes to ~/.local/share/gws-mcp/releases/<version> (the
# newest two are kept), the binary and gws-mcp-ctl to ~/.local/bin, settings to
# ~/.config/gws-mcp/backend.env and the database to ~/.local/state/gws-mcp.
set -euo pipefail

# Everything runs from main, called on the last line, so a partly downloaded
# script never runs.
main() {
  local repo="Danielw412/zero-auth-google-workspace-mcp"
  local share="${XDG_DATA_HOME:-$HOME/.local/share}/gws-mcp"
  local version="${GWS_MCP_VERSION:-}"

  say() { printf '\033[1m==>\033[0m %s\n' "$*"; }
  die() { printf 'error: %s\n' "$*" >&2; exit 1; }

  [[ $EUID -ne 0 ]] || die "run this as your normal user, not root (it installs a per-user service)"
  [[ $(uname -s) == Linux ]] || die "gws-mcp runs on Linux servers (systemd); this is $(uname -s)"
  local arch
  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) die "no release build for $(uname -m); build from source instead (docs/development.md)" ;;
  esac
  local cmd
  for cmd in curl tar sha256sum systemctl loginctl; do
    command -v "$cmd" >/dev/null || die "'$cmd' is required but not installed"
  done
  systemctl --user show-environment >/dev/null 2>&1 ||
    die "cannot reach your systemd user session. Log in as this user directly (SSH or console, not 'su'/'sudo -u') and try again."

  if [[ -z $version ]]; then
    version="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest")"
    version="${version##*/}"
    [[ $version == v* ]] || die "could not find the latest release of $repo"
  fi
  local pkg="gws-mcp-$version-linux-$arch"
  local base="https://github.com/$repo/releases/download/$version"

  local tmp
  tmp="$(mktemp -d)"
  # shellcheck disable=SC2064 # expand now: $tmp is local to main
  trap "rm -rf '$tmp'" EXIT
  say "Downloading gws-mcp $version for linux/$arch"
  curl -fsSL --retry 3 -o "$tmp/$pkg.tar.gz" "$base/$pkg.tar.gz" || die "download failed: $base/$pkg.tar.gz"
  curl -fsSL --retry 3 -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" || die "download failed: $base/SHA256SUMS"
  (cd "$tmp" && grep " $pkg.tar.gz\$" SHA256SUMS | sha256sum -c --quiet -) || die "checksum mismatch for $pkg.tar.gz"

  local dest="$share/releases/$version"
  rm -rf "$dest.new"
  mkdir -p "$dest.new"
  tar -xzf "$tmp/$pkg.tar.gz" -C "$dest.new" --strip-components=1
  rm -rf "$dest"
  mv "$dest.new" "$dest"
  ln -sfn "releases/$version" "$share/current"

  local updating=""
  [[ -f $HOME/.config/gws-mcp/backend.env ]] && updating=1

  say "Installing the service"
  BIN_SRC="$share/current/gws-mcp" "$share/current/deploy/install-backend.sh"

  # Keep the two newest releases (the current one always stays).
  local old
  while IFS= read -r old; do
    [[ -n $old && $old != "$version" ]] && rm -rf "${share:?}/releases/$old"
  done < <(ls -1t "$share/releases" | tail -n +3)

  case ":$PATH:" in
    *":$HOME/.local/bin:"*) ;;
    *) echo
       echo "NOTE: ~/.local/bin is not on your PATH. Add it, then open a new shell:"
       echo "  echo 'export PATH=\"\$HOME/.local/bin:\$PATH\"' >> ~/.bashrc" ;;
  esac

  echo
  if [[ -n $updating ]]; then
    say "gws-mcp $version is installed and running."
    echo "If the release notes say the Apps Script changed, paste the new gws-mcp.gs into your"
    echo "Apps Script project (the settings are kept) and, if you use the Web App, publish a new version."
    echo "Check everything with: gws-mcp-ctl status"
  else
    say "gws-mcp $version is installed and running. Next steps:"
    cat <<EOF

  1. Give this server a public HTTPS address for Google Apps Script:
       gws-mcp-ctl cloudflared        (guide: https://github.com/$repo/blob/main/docs/public-url.md)
  2. Connect your Google account (prints what to paste into Apps Script):
       gws-mcp-ctl apps-script https://<your-hostname>
  3. Connect your AI app:
       gws-mcp-ctl clients

Full guide: https://github.com/$repo#quick-start
EOF
  fi
}

main "$@"

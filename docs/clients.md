# Connecting MCP clients

`gws-mcp` serves MCP over Streamable HTTP at:

```
http://127.0.0.1:8767/mcp
```

It listens on the server's loopback interface only and has no login of its
own: anything that can reach that port on the server can use your Google
account. It refuses requests whose `Host` or `Origin` is not a loopback address,
which stops web pages from reaching it through your browser (DNS rebinding).

`gws-mcp-ctl clients` prints the snippets below with your actual address.

## Clients on the server

**Claude Code**

```bash
claude mcp add --transport http --scope user google-workspace http://127.0.0.1:8767/mcp
```

**Codex CLI** (`~/.codex/config.toml`)

```toml
[mcp_servers.google-workspace]
url = "http://127.0.0.1:8767/mcp"
```

**Cursor** (`~/.cursor/mcp.json`)

```json
{ "mcpServers": { "google-workspace": { "url": "http://127.0.0.1:8767/mcp" } } }
```

**VS Code** (`.vscode/mcp.json`, or **MCP: Open User Configuration**)

```json
{ "servers": { "google-workspace": { "type": "http", "url": "http://127.0.0.1:8767/mcp" } } }
```

**Clients that only support stdio servers** can use the
[`mcp-remote`](https://www.npmjs.com/package/mcp-remote) bridge (needs Node.js):

```json
{ "mcpServers": { "google-workspace": { "command": "npx", "args": ["-y", "mcp-remote", "http://127.0.0.1:8767/mcp"] } } }
```

## Clients on another computer

Forward the port over SSH. This works from Windows (built-in OpenSSH), macOS
and Linux:

```bash
ssh -N -L 8767:127.0.0.1:8767 you@your-server
```

Leave it running and configure the client on that computer exactly as above,
with `http://127.0.0.1:8767/mcp`. For a connection that survives reboots, use
your SSH client's auto-reconnect option (for example `autossh`) or a
[Tailscale](https://tailscale.com) network with `ssh -L` over it.

Do not publish port 8767 directly: it has no authentication.

## ChatGPT

ChatGPT connects to servers on the internet, so `gws-mcp` uses OpenAI's
**Secure MCP Tunnel**: a small `tunnel-client` daemon on your server keeps an
outbound connection to OpenAI and forwards ChatGPT's MCP requests to
`127.0.0.1:8767`. No port is opened and nothing is published.

1. Install OpenAI's `tunnel-client` to `/usr/local/bin/tunnel-client` (from
   OpenAI's Secure MCP Tunnel instructions; `tunnel-client help quickstart`
   explains it once installed).
2. At [platform.openai.com → Settings → Tunnels](https://platform.openai.com/settings/organization/tunnels),
   create a tunnel and note its ID (`tunnel_...`).
3. Create a **runtime** API key with the *Tunnels: Read* and *Use* permissions
   (not an admin key).
4. On the server:
   ```bash
   gws-mcp-ctl chatgpt --tunnel-id tunnel_...
   ```
   Paste the key when asked (input is hidden). It is stored in
   `~/.config/gws-mcp/chatgpt-tunnel.env` (mode 0600). The script writes the
   tunnel-client profile, runs `tunnel-client doctor`, and starts
   `gws-mcp-chatgpt.service`. Its status page is `http://127.0.0.1:8081/ui`.
5. In [ChatGPT's connector settings](https://chatgpt.com/#settings/Connectors),
   add the tunnel as a connector.

After you change the tool list (`TOOL_TIER`, `ENABLED_SERVICES`,
`MCP_ALLOW_WRITE`), click **Refresh** on the connector in ChatGPT.

ChatGPT's deep research uses the `search` and `fetch` tools, which search your
mail.

## Choosing how many tools to show

Some clients get slower or less accurate with long tool lists. `TOOL_TIER`
trims the list (the original Gmail tools, such as search, read and send, are
always included):

| `TOOL_TIER` | Tools | |
| --- | --- | --- |
| `core` | 50 | The everyday read and write tools |
| `extended` | 80 | Plus formatting, comments, sharing, ... |
| `complete` (default) | 110 | Everything |

```bash
gws-mcp-ctl set TOOL_TIER=core
gws-mcp-ctl set ENABLED_SERVICES=gmail,calendar,drive,docs   # only these services
gws-mcp-ctl set MCP_ALLOW_WRITE=false                        # read-only
```

Restart or reconnect the client afterwards so it fetches the new list.

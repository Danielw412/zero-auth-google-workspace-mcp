# Giving the server a public HTTPS address

Google Apps Script runs in Google's data centers, so it needs a public
`https://` address to reach `gws-mcp` on your server. What gets published is
the **sync API on port 8766** only:

* every request except `/healthz` needs the 256-bit `SYNC_SECRET`;
* the local client API (search, queueing mail) is refused through any proxy;
* the **MCP endpoint (port 8767) is never published**. Your AI clients reach it
  on the server itself, over SSH, or through OpenAI's tunnel ([clients.md](clients.md)).

`gws-mcp` only listens on `127.0.0.1`, so you need something that forwards
public HTTPS traffic to `http://127.0.0.1:8766`. Pick one:

| Option | Needs | Notes |
| --- | --- | --- |
| [Cloudflare Tunnel](#cloudflare-tunnel-recommended) | Free Cloudflare account and a domain on Cloudflare | No open ports, works behind home routers and CGNAT, `gws-mcp-ctl cloudflared` sets it up |
| [Tailscale Funnel](#tailscale-funnel) | Free Tailscale account | No domain needed; address is `https://<machine>.<tailnet>.ts.net` |
| [Your own reverse proxy](#your-own-reverse-proxy) | A server with a public IP, ports 80/443 open, a DNS name | Caddy, nginx, ... |

Whichever you choose, finish with:

```bash
gws-mcp-ctl apps-script https://<your-address>   # saves the address, prints the Apps Script settings
gws-mcp-ctl status                               # the "Public" checks must all say ok
```

## Cloudflare Tunnel (recommended)

You need a domain whose DNS is managed by Cloudflare (any domain works; a
cheap one is fine). The tunnel is an outbound connection from your server, so
no firewall ports need to be opened.

1. **Create the tunnel.** In the [Cloudflare dashboard](https://dash.cloudflare.com),
   open **Zero Trust → Networks → Tunnels** and click **Create a tunnel**.
   Choose **Cloudflared**, give it a name such as `gws-mcp`, and save.
2. **Copy the token.** The next page shows install commands. Copy any of them
   (for example the Debian one: `sudo cloudflared service install eyJ...`).
   Only the long `eyJ...` token in it matters.
3. **Connect the server.** On the server, as your normal user:
   ```bash
   gws-mcp-ctl cloudflared
   ```
   Enter your sudo password, then paste what you copied (the input is hidden).
   The script installs `cloudflared` from Cloudflare's apt repository if needed,
   stores the token in `/etc/cloudflared/gws-mcp.env` (readable by root only),
   installs `cloudflared.service`, and waits until the tunnel is connected. The
   dashboard now shows the tunnel as **Healthy**.
4. **Add a public hostname.** In the tunnel's settings, open **Public Hostname
   → Add a public hostname**:
   * **Subdomain:** for example `mcp`; **Domain:** your domain
   * **Service type:** `HTTP`; **URL:** `localhost:8766`

   Save. After a minute, `https://mcp.example.com/healthz` answers `{"ok":true}`.
5. Continue with `gws-mcp-ctl apps-script https://mcp.example.com`.

### Cloudflare settings that break Apps Script

Apps Script's requests come from Google servers and look like bots to
Cloudflare. If `setup` reports **HTTP 403** or an HTML page:

* Do **not** put Cloudflare Access (Zero Trust login) in front of the hostname.
* Turn off **Bot Fight Mode** (Security → Bots) for the domain, or add a WAF
  skip rule for your hostname.
* Make sure no redirect rule or "Always Use HTTPS" rewrite changes the path.

### Without the dashboard

If you prefer the CLI, create a locally managed tunnel with
`cloudflared tunnel create` and a `config.yml` whose ingress sends your
hostname to `http://localhost:8766`; see Cloudflare's
[documentation](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/do-more-with-tunnels/local-management/).
`gws-mcp-ctl cloudflared` only handles dashboard-managed (token) tunnels.

## Other options

### Tailscale Funnel

[Funnel](https://tailscale.com/kb/1223/funnel) publishes a local port at
`https://<machine>.<tailnet>.ts.net` with a valid certificate. With Tailscale
installed and Funnel enabled for your tailnet:

```bash
sudo tailscale funnel --bg 8766
```

Then use the `https://….ts.net` address it prints.

### Your own reverse proxy

Any HTTPS reverse proxy works if it forwards to `http://127.0.0.1:8766` and
sets the `X-Forwarded-For` header (most do by default). With
[Caddy](https://caddyserver.com), which also fetches the certificate, the whole
`Caddyfile` is:

```
mcp.example.com {
	reverse_proxy 127.0.0.1:8766
}
```

Do not forward port 8767.

### Why `X-Forwarded-For` matters

`gws-mcp` recognizes proxied requests by the `Cf-*`, `X-Forwarded-For` and
`Forwarded` headers and refuses its local client API on them, even with the
right `API_SECRET` (defense in depth; that secret never leaves the server).
`gws-mcp-ctl status` checks this: the lines *"client API refused remotely"* must
say `ok`. If they fail, configure your proxy to send `X-Forwarded-For`.

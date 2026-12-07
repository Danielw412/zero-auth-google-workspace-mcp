# Security

This project connects AI assistants to a Google account, so security reports
are very welcome.

## Reporting a vulnerability

Please report privately through GitHub:
**Security → Report a vulnerability** on this repository
([private advisory form](https://github.com/Danielw412/zero-auth-google-workspace-mcp/security/advisories/new)).
Do not open a public issue for it. Include the version (`gws-mcp-ctl version`),
what an attacker needs, and how to reproduce it.

Only the latest release receives fixes.

## Scope

In scope: anything that lets someone other than the account owner read or
change data through `gws-mcp` or the Apps Script bridge, for example bypassing
the sync secret, forging Web App requests, reaching the MCP endpoint from
outside the server, escaping the file-conversion sandbox, or Apps Script
contacting hosts outside its allowlist.

Out of scope: attacks that need control of the server or of the Google
account, and a model being persuaded by content it reads to use tools the user
gave it (the design limits this with the send delay, read-only mode and
untrusted-content marking, but cannot prevent it).

The security model is described in [docs/architecture.md](docs/architecture.md#security-model).

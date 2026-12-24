# Security and approvals

CastBot is designed around strict isolation between your credentials, the control plane, and each agent's machine.

## Account security

- **Sign-in**: Email and password (12 to 1024 characters) with brute-force lockout protection. Passwords are never logged.
- **Two-factor authentication (TOTP)**: Optional authenticator app 2FA with recovery codes and 30-day trusted devices. Manage under **Settings -> Account -> Two-factor**.
- **Sessions**: Review and sign out all other active sessions from **Settings -> Account -> Sign out other sessions**.
- **CSRF and headers**: Every mutating browser form validates same-origin headers and CSRF tokens. Responses send strict `Content-Security-Policy`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, and `Referrer-Policy: no-referrer`.
- **Per-user tenant isolation**: Every database table holding user data is scoped by `user_id` (and `workspace_id`). One user cannot read or alter another user's agents, threads, files, secrets, routines, connections, or spend caps.

## Tool permissions and approval cards

Every built-in tool and connection tool has one of four permission levels:

| Level | Behavior |
| --- | --- |
| **Always allow** | Runs immediately without pausing (default for read-only tools) |
| **Ask** | Pauses and shows an approval card in the chat and Approvals panel (default for write tools, `bash`, and `desktop_goto`) |
| **Auto** | Runs the control-plane risk evaluator: low-risk calls approve automatically without a card; high-risk or ambiguous calls fall back to an approval card. `Auto` never silently denies a call. For `write_file` and `edit_file`, normal workspace paths classify as low risk while paths with `..`, paths outside `/app/agent`, `.ssh`, `.git/hooks`, `.git/config`, `.env*`, `agent.yaml`, and `mcp/` classify as high risk. For `web_fetch`, non-HTTP(S), credentialed, loopback, private, link-local, and metadata URLs classify as high risk |
| **Deny** | Keeps the tool listed so the agent sees it is disabled, and blocks every call |

When an approval card appears:

- **Approve**: Allows that exact call once.
- **Always approve**: Approves this call and auto-approves matching calls for the remainder of the current prompt.
- **Deny**: Blocks the call and returns a refusal to the agent.
- **Expiration**: Unanswered approval cards expire automatically after **10 minutes** (secret request cards expire after **60 minutes**).
- **Hash-bound connection approvals**: For mutating connection calls (HTTP, Git, MCP, custom remote MCP), the approval is bound to the exact SHA-256 hash of the method, path, query, body, or canonical tool arguments, and consumed once.

## Secret and command isolation

- **Encrypted vault**: All secrets, model keys, and connection tokens are encrypted at rest with NaCl secretbox using `CASTBOT_SECRETS_KEY` (64 hex characters in `castbot.env`, mode `0600`, distinct from `CASTBOT_SESSION_KEY`).
- **Connection tokens never enter machines**: Catalog connections, custom remote MCP credentials, and OAuth tokens stay on the control plane. Agents call a loopback egress proxy (`127.0.0.1:8090`), and the host verifies allowlisted HTTPS hosts, blocks private/loopback IPs and unsafe redirects, attaches the token, and scrubs any echoed token from responses.
- **Proxied model keys**: On current runtime images, model provider keys stay on the control plane too. Castlet forwards model requests with a per-boot placeholder, and the host adds the provider key, checks spend caps, and enforces rate/concurrency limits.
- **Command environment scrubbing**: Shell commands run as the unprivileged `agent` user (not the `castlet` or runtime user), cannot read `/app/.cast` or `/app/.castlet`, and receive a scrubbed environment (`PATH`, `HOME`, `LANG`, `TERM`, `TZ`, workspace, install prefixes). Granted agent secrets are hidden from shell commands unless you explicitly check **Available to commands** on that secret; model keys are never exposed to commands.
- **Untrusted-origin tool fence**: Shared-bot grantee turns, multi-human group turns, routine webhooks, and inbound Slack/Telegram messages cannot invoke owner-scoped control-plane tools (`create_agent`, `account_overview`, `list_secret_names`, `update_name`, `request_secret`, delegation handoffs, and similar). Reading static CastBot product documentation (`docs` skill) remains safe everywhere because it accesses zero user data.

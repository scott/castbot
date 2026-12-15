# AGENTS.md

Rules for anyone (human or agent) working in this repository.

## Stack
- Go for the server and the in-VM supervisor (castlet).
- SQLite for storage (WAL mode). No other database without an approved plan change.
- htmx and server-rendered HTML for the UI, with SSE for streaming. Keep client JS small and plain; no SPA framework or JS build chain without an approved plan change.
- Agents are CastAgent agents run by the unmodified Cast runtime on DigitalOcean MicroVMs. Talk to them only through the `AgentHost` interface.

## Workflow
- One PR per slice from the plan. Keep each PR scoped to its slice.
- Open PRs as drafts only. A reviewer merges; authors do not merge their own PRs.
- Tests before merge: `gofmt`, `go vet`, and `go test -race ./...` must pass, plus any slice-specific evidence (screenshots at 1280 px and 390 px with no sideways scroll for UI work).
- Documentation is part of every task. Update the relevant file(s) in `docs/` (and `internal/docs/catalog.go` if adding a new page) in the same PR as any feature, setup, CLI, connection, env var, or agent tool change.
- Every table that holds user data carries `user_id` (and `workspace_id`) and every query is scoped by it. Add an authorization test for each new handler that proves one user cannot read or change another user's rows.

## Secrets
- Never commit secrets, tokens, API keys, passwords, private keys, or `.env` files. Use demo data only in tests, fixtures, and screenshots.
- Never print or log tokens or credentials, including in test output and CI logs.
- Secret scanning (gitleaks) will run in CI; a finding blocks merge.

## Commits
- Use a noreply commit identity. No `Co-authored-by` trailers.

## Documentation
- `docs/*.md` and `docs/connections/*.md` are the single source of truth, embedded via `docs/embed.go` into both the searchable in-app `/docs` UI and the built-in agent `docs` skill (`list_docs`, `search_docs`, `read_doc`).
- Mandatory doc hook on every task/feature: before finishing any task that adds, changes, or removes a capability, setup method, environment variable, CLI command, connection, permission policy, or agent skill/tool, update the matching guide(s) in the same PR:
  - Overview and capability map: `docs/overview.md`, `docs/getting-started.md`
  - Install, Docker, Ollama, `castbot.env`: `docs/INSTALL.md`
  - Deploy, releases, admin/server CLI, runtime image: `docs/DEPLOY.md`, `docs/RELEASE.md`, `docs/admin.md`, `docs/runtime.md`
  - Agents, chat, files, threads: `docs/agents.md`
  - Groups, delegation, workspace sharing: `docs/collaboration.md`
  - Machines, sizes, Replace/Resize/Rollback: `docs/machines.md`
  - Browser, Computer, vision snapshots: `docs/computer.md`
  - Routines and webhooks: `docs/routines.md`
  - Hosted pages: `docs/pages.md`
  - Notifications and SMTP: `docs/notifications.md`
  - Inbound Slack/Telegram chat routing: `docs/inbound-chat.md`
  - Security, 2FA, approvals: `docs/security-approvals.md`
  - Secrets vault: `docs/secrets.md`
  - Model providers, usage metering, spend caps: `docs/providers.md`
  - Catalog connections and custom remote MCP: `docs/connections.md`, `docs/connections/<id>.md`
  - Built-in agent skills and tools: `docs/agent-skills.md`
  - Cast CLI: `docs/cli.md`
- When adding a new doc file under `docs/`, register it in `internal/docs/catalog.go` (slug, category, title, summary, keywords).
- Keep `internal/docstool` free of `docs` imports so documentation edits do not change the guest runtime image hash.
- Verification: `go test -race ./internal/docs/... ./internal/docstool/...` runs in CI and fails if any doc file is unregistered, contains an em dash, has a broken internal link/anchor, or misses a catalog connection or `castbot.env.example` variable.

## Writing
- No em dashes in code comments, docs, UI copy, commit messages, or PR text.
- Product copy uses the castbot brand only; no third-party product names or marks in the UI.

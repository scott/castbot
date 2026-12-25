# Overview

CastBot is a self-hosted web control plane for Cast agents. Each agent lives in its own isolated machine (a DigitalOcean MicroVM or a local Docker container), pauses automatically when idle, and wakes when a message, routine, webhook, or inbound chat arrives.

## Core concepts

- **Control plane**: A Go and SQLite server with a server-rendered htmx web UI and Server-Sent Events (SSE) streaming. It manages accounts, threads, approvals, encrypted secrets, connection proxies, routines, notifications, and machine lifecycle.
- **Agents**: Each agent has its own instructions, model, tool permissions, workspace files, memory, and dedicated machine. Replies stream live into the thread; if the browser disconnects, work continues on the machine and catches up when you return.
- **CastBot assistant**: A fresh install creates a first agent named `CastBot` in your Pinned section. It acts as your personal assistant, knows how to use CastBot, can consult this documentation directly, and can delegate work to other agents on your account.
- **Encrypted vault**: Model keys, agent environment secrets, and connection tokens live in your encrypted SQLite vault (`CASTBOT_SECRETS_KEY`). Values are never displayed again after saving. Connection tokens and proxied model keys never enter agent machines.
- **Approvals and guardrails**: Read tools run without interrupting you, while write tools wait on an approval card (or use `Auto` risk evaluation). You can approve once, always approve for the current prompt, or deny.
- **Multi-user workspaces**: An owner can invite workspace members. Each person has their own agents, secrets, connections, and machines, while owners can share specific bots and create multi-human, multi-agent group chats.

## Capability map

| Area | What you can do | Guide |
| --- | --- | --- |
| Setup and hosting | One-line server install, non-interactive automation, local Docker quickstart, local Ollama, manual dev echo mode | [Install and setup](INSTALL.md) |
| Agents and chat | Describe-to-create, starter templates, manual form, GitHub/archive import, streaming chat, composer voice dictation, file uploads and previews, threads, Memory inspector/editor, cross-thread search, shared workspace knowledge | [Agents and chat](agents.md) |
| Collaboration | Groups, `@Name` mentions, delegation and handoffs, workspace members, sharing agents, sidebar sections | [Collaboration and groups](collaboration.md) |
| Machines | DigitalOcean MicroVMs, local Docker containers, sizes, auto-pause/wake, Replace, Resize, Rollback | [Machines](machines.md) |
| Browser and computer | Medium-tier lightweight browser, Large-tier full Linux Xfce desktop, interactive control, handback, redacted vision | [Browser and computer](computer.md) |
| Automation | Cron routines, timezones, missed-run policies, inbound HMAC webhooks, inbound email triggers, save completed threads as routines or reusable skills | [Routines and webhooks](routines.md) |
| Hosted pages | Agent-generated reports, dashboards, trackers, explainers, safe interactive page action forms, and sharing links | [Hosted pages](pages.md) |
| Alerts and messaging | Browser push, Slack, Telegram, and Email alerts; inbound Slack and Telegram chat routing | [Notifications](notifications.md), [Inbound chat](inbound-chat.md) |
| Models and budgets | 7 keyed providers + local Ollama, host model proxy, token metering, daily and monthly spend caps | [Providers and budgets](providers.md) |
| Connections and MCP | 12 built-in catalog integrations, OAuth or tokens, Shell Actions, custom remote HTTPS MCP servers | [Connections and MCP](connections.md) |
| Security and vault | Password + optional TOTP 2FA, approval cards, Auto mode, secret scrubbing, masked chat secret cards | [Security and approvals](security-approvals.md), [Secrets vault](secrets.md) |
| Agent skills and CLI | Built-in tools every agent can call, Cast CLI connect/import, Host Admin CLI, self-updates | [Agent skills](agent-skills.md), [Cast CLI](cli.md), [Admin CLI](admin.md) |

## Reading docs inside CastBot

You can open this documentation at any time inside CastBot from the **Docs** link in the sidebar footer (or on mobile from the top bar) and search across every page and section. The global sidebar search (`/`) also returns matching documentation pages alongside your agents and files.

Every CastBot agent also has a built-in `docs` skill (`list_docs`, `search_docs`, `read_doc`) so you can ask any agent how to configure or use a CastBot feature and it will look up the exact steps here.

# Built-in agent skills

Every CastBot agent automatically receives a set of built-in skills and MCP tools when its machine pulls its bundle. You do not have to install or configure these manually.

On current runtime images, agents call these directly as MCP tools. On older images (before **Replace machine**), the control plane also supports markdown fallback fences so agents keep working seamlessly.

## Documentation (`docs`)

Allows any agent to quickly and efficiently browse, search, and read CastBot's built-in documentation without guessing or hallucinating setup steps.

- **MCP server**: `agents` (`castbot-mcp agents`)
- **Skill path**: `skills/docs/SKILL.md`
- **Tools**:
  - `list_docs(category?)`: Returns a compact table of contents (slug, category, title, summary, and section headings).
  - `search_docs(query, limit?)`: Full-text search across all CastBot docs, returning ranked matches with slug, section heading, and focused snippets.
  - `read_doc(slug, section?)`: Reads one documentation page, or a single named section of a page to minimize token usage.
- **Fallback fence**: `castbot-docs`
- **Scope**: Read-only static product documentation; accesses zero user data and works on every agent turn.

## Memory and shared workspace knowledge (`memory`)

Lets an agent search its own earlier threads and consult shared workspace knowledge notes maintained by the team.

- **MCP server**: `agents` (`castbot-mcp agents`)
- **Skill path**: `skills/memory/SKILL.md`
- **Tools**:
  - `search_memory(query, limit?)`: SQLite FTS5 full-text search across this agent's past threads and routine runs. Restricted to owner-authored turns (blocked on shared-bot grantee turns, multi-human groups, and external webhook/Slack/Telegram runs).
  - `list_knowledge()`: Lists active shared workspace knowledge notes (slug, title, tags, update time).
  - `search_knowledge(query, limit?)`: SQLite FTS5 search across shared workspace knowledge notes.
  - `read_knowledge(slug)`: Reads one shared workspace knowledge note (up to 40 KiB).
- **Fallback fence**: `castbot-memory`
- **Scope**: Shared workspace knowledge tools are read-only, scoped to the agent's workspace, and blocked on untrusted external webhook, Slack, and Telegram turns.

## Create agents (`create-agent`)

Lets an agent create another agent on your account when you explicitly ask and describe its job or pick a starter template.

- **Skill path**: `skills/create-agent/SKILL.md`
- **Tools**: `create_agent(description?, template?, name?)`, `list_agent_templates()`, `list_agents()`
- **Fallback fence**: `castbot-create`

## Routines (`routines`)

Lets an agent inspect, create, update, pause, delete, or trigger its own scheduled routines.

- **Skill path**: `skills/routines/SKILL.md`
- **Tools**: `list_routines()`, `create_routine(name, cron, prompt, timezone?, missed?, approval?)`, `update_routine(id, ...)`, `delete_routine(id)`, `run_routine(id)`
- **Fallback fence**: `castbot-routine`

## API keys and secret requests (`api-keys`)

Lets an agent ask you for a connection token or named API key via a masked card in chat (never plaintext in chat) or request deletion via an approval card.

- **MCP server**: `request_secret` (`castbot-mcp request_secret`)
- **Skill path**: `skills/api-keys/SKILL.md`
- **Tools**: `request_secret(connection, reason, name?, label?)`, `delete_secret(name, reason)`
- **Fallback fence**: `castbot-secret`

## Account read tools (`account`)

Read-only tools to inspect this agent, its machine, usage, approvals, secrets metadata, files, connections, and account overview without exposing secret values.

- **Skill path**: `skills/account/SKILL.md`
- **Tools**: `describe_me`, `account_usage`, `machine_status`, `approval_history(query?)`, `routine_runs(id?)`, `list_secret_names`, `list_files`, `list_connections`, `list_cli_tokens`, `account_overview`, `search_account(query)`
- **Fallback fence**: `castbot-account`

## Groups and sidebar sections (`groups`)

Lets an agent create or edit group chats and organize sidebar sections when you ask.

- **Skill path**: `skills/groups/SKILL.md`
- **Tools**: `create_group`, `update_group`, `add_group_members`, `remove_group_members`, `delete_group`, `pin_group`, `unpin_group`, `create_section`, `rename_section`, `delete_section`, `move_agents`, `place_group`
- **Fallback fence**: `castbot-organize`

## Machine control (`machine`)

Lets an agent start, retry, pause, wake, or refresh its own machine when you ask.

- **Skill path**: `skills/machine/SKILL.md`
- **Tools**: `start_machine`, `retry_machine`, `pause_machine`, `wake_machine`, `refresh_machine`
- **Fallback fence**: `castbot-machine`

## Threads and chat control (`chat`)

Lets an agent stop an active reply, retry a failed run, list its threads, open another thread from Chat, or react to the person's latest message with an emoji.

- **Skill path**: `skills/chat/SKILL.md`
- **Tools**: `stop_reply(thread?)`, `retry_run(thread?)`, `list_threads()`, `open_thread(thread)`, `react_message(emoji)`
- **Fallback fence**: `castbot-chat`

## Account settings (`settings`)

Lets an agent update your display name or theme (`dark`, `light`, `system`) when you ask. Password, email, 2FA, and sign-out remain strictly on the Settings screen.

- **Skill path**: `skills/settings/SKILL.md`
- **Tools**: `update_name(name)`, `set_theme(theme)`
- **Fallback fence**: `castbot-settings`

## Hosted pages (`pages`)

Lets an agent build, update, rename, delete, list, read, and share structured hosted pages.

- **Skill path**: `skills/pages/SKILL.md`
- **Tools**: `create_page`, `update_page`, `rename_page`, `delete_page`, `list_pages`, `read_page`, `share_page`
- **Fallback fence**: `castbot-page`

## Browser and computer (`computer`)

Lets an agent drive the guest browser (Medium tier) or full Linux desktop (Large tier) and hand control back to you for sensitive steps.

- **MCP server**: `desktop` (`castbot-mcp desktop`)
- **Skill path**: `skills/computer/SKILL.md`
- **Tools**: `desktop_open`, `desktop_goto`, `desktop_snapshot`, `desktop_vision_snapshot` (opt-in), `desktop_click`, `desktop_type`, `desktop_key`, `desktop_scroll`, `desktop_handback`

## Runtime context tool

- `context_size`: Always registered in the runtime image (not affected by Shell Actions). Reports the agent's current estimated token usage and compaction budget.

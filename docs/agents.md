# Agents and chat

Every agent in CastBot is an independent assistant with its own chat history, threads, instructions, model selection, tool permissions, workspace files, memory, and dedicated machine.

## Creating an agent

There are five ways to create an agent:

1. **Describe-to-create (`/new-agent`)**: Click the **+** button in the sidebar and describe what you want the agent to do in plain language. CastBot drafts a setup card (name, title, description, instructions, model, permissions) that you can edit, refine, or confirm.
2. **Starter templates (`/new-agent`)**: Pick from curated starter templates (such as PR Reviewer, Inbox Triage, Ops Watchdog, Research Analyst, Daily Digest, Issue Triager, Content Editor, and Deploy Monitor) right on `/new-agent`. Selecting a template pre-fills the setup card with practical instructions, default tier, and optional connection and starter routine notes so you can review, customize, pick your model, and create without requiring any connections up front.
3. **Ask an existing agent in chat**: Tell CastBot (or any agent) to create a new agent from a description or starter template slug. The agent calls `create_agent` (or `list_agent_templates` to browse options), saves the agent, and returns a link to it.
4. **Manual form (`/new-agent?advanced=1`)**: Configure every field directly: name, short title, description (shown to other agents for delegation, up to 160 characters), primary model and optional fallback models, machine host (**MicroVM (DigitalOcean)** or **Docker container (this server)** when both backends are configured), machine size or Docker CPU/memory limits, idle auto-pause timeout, color, avatar, delegation toggle, instructions, and per-tool permissions.
5. **Import**: Import an existing agent definition from a GitHub repository URL or an archive upload.

## Agent settings and bundles

When you edit an agent (`/agents/{id}/edit`), CastBot stores its configuration as a versioned bundle (`agent.yaml` and `instructions.md`). When the machine pulls its bundle, CastBot automatically merges:

- Built-in skills (`docs`, `memory`, `create-agent`, `routines`, `api-keys`, `account`, `groups`, `machine`, `chat`, `settings`, `pages`, and `computer`).
- MCP command shims (`mcp/agents.yaml`, `mcp/request_secret.yaml`, `mcp/desktop.yaml`, and shims for any enabled catalog or custom remote MCP connections).
- Account-level tool permissions from **Settings -> Connections** (including Shell Actions).

Changing an agent's instructions, model, or settings reloads a running machine in place without replacing it. Paused machines pick up the new bundle on their next wake.

## Streaming chat and threads

- **Live streaming**: Replies stream over Server-Sent Events (SSE). Progress steps and tool calls appear cleanly above the final answer. If your browser drops or you switch devices, the run keeps going on the machine and catches up when you return.
- **Stop and retry**: Click **Stop** during an active reply to halt the run and terminate any child command processes it spawned. Failed runs offer a **Retry** button right in the thread.
- **Threads**: Every agent has a primary chat thread plus separate threads for each routine run and inbound webhook or chat route. Use the thread switcher bar at the top of the chat (or ask the agent via `list_threads` and `open_thread`) to jump between them.
- **Save thread as routine or skill**: On any completed owner-authored agent thread, click **Save as routine / skill** in the chat header to turn the workflow into either a pre-filled scheduled/webhook routine draft or a validated custom `skills/<slug>/SKILL.md` file stored in the agent's bundle. CastBot scrubs any secret-shaped tokens from the thread before drafting and restricts this action strictly to the agent owner (hidden on shared-bot views and multi-human group threads).
- **Markdown and copy**: Agent replies render GitHub Flavored Markdown (tables, code blocks with one-click copy, lists, quotes). Click the copy button below any reply to copy its raw markdown.
- **Emoji replies and bot reactions**: Click the emoji icon next to the copy button on any bot-written message to pick from a short list of emoticons (thumbs up, thumbs down, heart, celebrate, eyes, thinking) and send that emoji straight to the bot as a reply. Bots can also react to your messages with an emoji (such as thumbs up to indicate acceptance or understanding) via the built-in `react_message` tool.
- **Voice dictation**: When your browser supports the Web Speech API (`SpeechRecognition`), a microphone button appears in both agent chat and group chat composers. Dictated speech appends directly into the text box for review and editing before sending (CastBot never auto-sends dictated text). If your browser lacks native speech recognition, you can optionally use a server-proxied short-clip fallback (`POST /agents/{id}/transcribe`) backed by your OpenAI provider key or a local OpenAI-compatible Whisper endpoint (`CASTBOT_WHISPER_URL`). Audio clips are capped at 3 MiB / 60 seconds, proxied strictly in memory, and never saved to disk or SQLite.

## Files and uploads

- **Attach files in chat**: Use the paperclip button in the composer (or drag and drop) to upload files directly to the agent's workspace.
- **Files panel**: Open the agent panel and switch to **Files** to browse both uploaded files and files the agent created inside `workspace/`.
- **Preview and download**: Preview text and code files in a modal, download individual files, or download the workspace as an archive.
- **Search**: Use the sidebar search bar (`/`) to search across agent names, workspace filenames across all your agents, and CastBot documentation. Paused agents show their last cached file list without waking the machine.
- **Collapsible sidebar**: On desktop viewports, click the collapse button in the top of the left sidebar or drag its right border left to shrink the menu to a compact icon rail showing only your bot avatars, status indicators, and badges. Drag the border right to resize or expand it back (or double-click the border to toggle). Both width and collapsed state persist in your browser, and pressing `/` expands the sidebar and focuses search.
- **Resizable agent panel**: On desktop viewports, drag the vertical divider between the chat column and the right-hand agent panel (or focus it and use the Left/Right arrow keys) to resize the panel between 300 px and 760 px. Double-click the divider to reset to the default width. The chosen width persists in your browser across tabs, agent switches, and reloads.
- **Low-disk protection**: If the control plane disk runs low on free space, new uploads pause automatically with a clear status banner rather than failing mid-write.

## Model context and memory

Each agent's machine maintains persistent memory under `memory/` (including durable notes such as `memory/notes.md`) and live model context in `memory/context/` (mode 0600). When the context passes half of the model's context window, the guest automatically summarizes older turns while keeping the latest 8 messages verbatim, and truncates oversized tool outputs at 32,000 characters. The full transcript in CastBot's database is never compacted or rewritten. Agents can inspect their context budget with the built-in `context_size` tool.

Open the **Memory** tab in the agent panel to:

- **Inspect and edit durable notes (`Notes`)**: View, create, edit, or delete markdown and text notes under `memory/` (such as `notes.md` or topic notes) while the machine is running. Internal runtime files (`memory/context/*`, `memory/memory.db`) remain read-only so they cannot be corrupted accidentally. Opening the tab never wakes a paused machine automatically.
- **Search across threads (`Search`)**: Run full-text SQLite FTS5 search across all of the agent's direct chats, routine runs, Cast CLI sessions, and inbound threads, and jump directly to matching threads.
- **Manage shared workspace knowledge (`Shared`)**: Create, search, and maintain shared markdown notes accessible read-only to every agent in the workspace via the built-in `memory` skill (`list_knowledge`, `search_knowledge`, `read_knowledge`).

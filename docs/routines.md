# Routines and webhooks

Routines let an agent run a saved prompt automatically on a cron schedule or when triggered by an external HTTP webhook. Every execution runs on that agent's machine in its own dedicated thread so scheduled work stays organized and separate from your main chat.

## Scheduled routines

Create and manage routines from an agent's **Routines** panel, turn any completed owner-authored thread into a routine with **Save as routine / skill**, or ask the agent in chat using the `routines` skill (`list_routines`, `create_routine`, `update_routine`, `delete_routine`, `run_routine`). Both the empty Routines panel and the **New routine** editor include curated starter routine templates (for scheduled checks and inbound webhook triage) that pre-fill the form for quick customization.

Each routine has:

- **Name**: Short label shown in the Routines list and thread markers.
- **Schedule (cron)**: Standard 5-field cron expression (`minute hour day-of-month month day-of-week`). The panel previews the next scheduled run times live as you edit.
- **Timezone**: IANA timezone (for example `America/Denver`, `UTC`, `Europe/London`) so schedules respect daylight saving time.
- **Prompt**: The instructions sent to the agent when the routine fires.
- **Missed-run policy**: Choose what happens if CastBot was offline when a run was due (`skip` or `catch_up`).
- **Approval policy**: Choose what happens if a routine tries to run a tool that requires approval (`ask` to wait on an approval card and alert you, or `deny` to refuse unattended writes immediately).
- **Enabled / paused**: Pause a routine without deleting it, or click **Run now** to start an immediate run in a new thread.

If the agent's machine is paused when a routine fires, CastBot automatically wakes the machine (with a 90-second wake budget), runs the prompt, and posts a clickable run marker into the agent's chat.

## Inbound routine webhooks

Any routine can also be triggered by external systems (CI pipelines, GitHub webhooks, monitoring alerts, Zapier/Make, cron services) via a dedicated HTTPS webhook URL: `/hooks/routines/<webhook-id>`.

### Configuring a webhook

Open an agent's **Routines** panel, expand the routine's webhook settings, and generate a webhook URL and secret:

- **Secret shown once**: The HMAC signing secret is shown once upon creation or rotation and stored encrypted in your vault.
- **Rotation and revocation**: Click **Rotate secret** to invalidate the old secret immediately and issue a new one, or **Revoke** to disable webhook triggers on that routine.
- **Rate limits**: Configure per-routine rate limits (in addition to CastBot's built-in per-IP rate limit of 60 requests/minute).

### Request verification and limits

CastBot enforces strict verification on every inbound webhook request:

- **HMAC-SHA256 signature**: Requests must include a valid HMAC signature over the raw request body using the routine's webhook secret (supporting standard timestamped replay-protected signatures with a **5-minute replay window**).
- **Body caps**: Raw request bodies are capped at 256 KiB; payloads injected into the routine prompt are capped at 16 KiB (with truncation clearly marked).
- **Untrusted origin isolation**: Webhook-triggered runs are marked as untrusted external ingress. They **cannot** invoke owner-scoped control-plane tools (creating agents, editing settings, reading secrets/account overview, delegating to other agents, or opening secret request cards).
- **Notifications**: Enable **Routine failures** or **Routine completions** in **Settings -> Notifications** to get alerted whenever a scheduled or webhook routine finishes or fails.

## Inbound email triggers

Routines can also be triggered by incoming emails without exposing credentials to the agent machine or running external glue services. Choose **Email** as the trigger mode when creating or editing a routine, then configure one of two delivery modes in the routine's **Inbound email trigger** card:

1. **Signed inbound webhook (`/hooks/email/<token>`)**: Point an email forwarding gateway (Postmark, SendGrid, Mailgun, or Cloudflare Email Workers) at the one-time trigger URL. Supports the same HMAC-SHA256 / timestamped signature verification, sliding-window rate limits, and delivery-key deduplication as routine webhooks.
2. **Opt-in Google inbox watcher**: For accounts with `GOOGLE_CONNECTION` enabled, CastBot periodically checks recent messages on the control plane (filtering by sender allowlist, subject prefix, or Gmail label) and tracks the last seen message ID in SQLite so each matching email triggers strictly once.

### Email trigger safety

- **Fail-closed filters**: An email trigger refuses to fire unless you configure at least one explicit filter rule (sender allowlist of exact emails or `@domain.com` rules, subject prefix, or Gmail label in Google watcher mode).
- **Safe email framing**: Headers and bodies are stripped of control characters, bodies are capped at 16 KiB (with truncation clearly marked), and attachments are included as metadata only (filename, content type, size).
- **Untrusted origin fence**: Email-triggered runs carry the `email` untrusted origin and cannot invoke owner-scoped control-plane MCP tools, post-run tool fences, secret requests, workspace knowledge reads, or delegation handoffs. They honor the routine's approval policy (`wait` or `deny`) and emit routine notifications.

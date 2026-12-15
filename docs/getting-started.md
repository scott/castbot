# Getting started

This guide walks through your first five minutes after installing CastBot. If you have not installed CastBot yet, start with [Install and setup](INSTALL.md).

## 1. Sign in

Open your CastBot URL (`https://<your-hostname>/login` for a server install, or `http://127.0.0.1:8080/login` for a local install) and sign in with the email and password created during setup.

You can optionally enable two-factor authentication (TOTP authenticator app) later under **Settings -> Account -> Two-factor**.

## 2. Add a model provider key (or Ollama)

Agents need a model provider before they can reply:

1. Open **Settings -> Secrets** (`/settings/secrets`).
2. Under **Model keys**, click **Add key** for any supported provider (OpenRouter, DigitalOcean, OpenAI, Anthropic, Google Gemini, xAI, or OpenCode Go).
3. Paste the API key and save. The key is encrypted in your vault and never displayed again.

If you are running locally with Ollama, set `OLLAMA_BASE_URL=http://127.0.0.1:11434` in `castbot.env` (or the environment) and restart CastBot. No API key is needed for `ollama/<model>` models.

See [Providers and budgets](providers.md) for details on live model discovery, proxied inference, and spend caps.

## 3. Start the CastBot assistant

A fresh install creates one pinned agent named **CastBot**:

1. Click **CastBot** in the sidebar.
2. Click **Start** to provision its machine (DigitalOcean MicroVM or local Docker container).
3. Wait for the machine status chip to turn green (`Running`). CastBot sends a short greeting once its first boot succeeds.

If you skipped adding a model key during install, open CastBot's edit page (`Edit` in the agent panel) to pick a model for the provider key you just added before starting.

## 4. Create your first custom agent

Click the **+** button at the top of the sidebar (`/new-agent`), or simply ask CastBot in chat: *"Create a new agent that monitors my GitHub PRs and summarizes open issues."*

In `/new-agent` you can:
- **Describe** the agent in plain English and let CastBot draft its name, instructions, model, and tool permissions as a reviewable setup card.
- **Configure manually** via the full agent form (name, title, description, model, machine size, idle timeout, instructions, skills, and permissions).
- **Import** an agent bundle from a GitHub repository or uploaded archive.

## 5. Next steps

- **Connect outside tools**: Open **Settings -> Connections** to connect GitHub, DigitalOcean, Google, Slack, Linear, Notion, Sentry, Cloudflare, Todoist, Stripe, Telegram, Web search, or a custom remote HTTPS MCP server. See [Connections and MCP](connections.md).
- **Automate recurring work**: Open an agent's **Routines** panel to schedule cron prompts or create an inbound webhook URL. See [Routines and webhooks](routines.md).
- **Set spend guardrails**: Open **Settings -> Usage** to set daily or monthly spend caps for your account or individual agents. See [Providers and budgets](providers.md).
- **Turn on alerts**: Open **Settings -> Notifications** to enable browser push notifications, Slack, Telegram, or email alerts when an agent waits for approval. See [Notifications](notifications.md).

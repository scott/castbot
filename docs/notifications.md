# Notifications

CastBot can notify you outside the browser tab when an agent needs your attention, so you do not have to keep the web UI open while long tasks or scheduled routines run.

Open **Settings -> Notifications** (`/settings/notifications`) to configure events and delivery channels.

## Events you can subscribe to

Choose which events send alerts across your enabled channels and push devices:

- **Approvals**: Tool and connection requests waiting on your approval decision. Alerts include a clear warning prefix if suspicious hidden, bidirectional, control, or mixed-script characters are detected in the call.
- **Secret requests**: Masked card requests from an agent asking to add or delete a secret.
- **Routine failures**: Scheduled or webhook routines that fail or expire before finishing.
- **Routine completions**: Scheduled routines that finish normally.

If an approval or secret request is already resolved before delivery retries, CastBot skips stale alerts automatically.

## Delivery channels

### 1. Browser push (Web Push / PWA)

Receive native desktop and mobile notifications even when the CastBot tab is closed. Tapping a notification opens the exact approval, agent, or thread in CastBot.

1. Open **Settings -> Notifications**.
2. Optionally enter a device label (for example `Laptop Chrome` or `Work Phone`).
3. Click **Enable on this browser** and grant notification permission.
4. Use **Send test** on any registered device to verify delivery, or **Remove** to revoke a device.

CastBot automatically generates and stores VAPID keys locally; no external push service account is required. Because CastBot includes a web app manifest and service worker, you can also install it as a PWA on desktop or mobile.

### 2. Slack

Deliver alerts to a Slack channel using either:

- **Slack connection**: Uses your existing bot connected in **Settings -> Connections -> Slack**. Provide the target public (`C...`) or private (`G...`) channel ID that the bot has joined. For runtime and connection approvals, CastBot includes interactive Block Kit **Approve** and **Deny** buttons; clicking a button updates the message to show the settled status and removes the buttons.
- **Incoming webhook**: Paste a Slack incoming webhook URL (`https://hooks.slack.com/services/...`). The URL is stored encrypted in your vault and never displayed again. Incoming webhooks deliver text alerts only (no interactive buttons).

### 3. Telegram

Uses your Telegram bot connected in **Settings -> Connections -> Telegram**. Leave **Chat ID override** blank to deliver to your connection's default chat ID, or specify a custom chat or group ID (such as `-1001234567890`). For runtime and connection approvals, CastBot attaches inline keyboard **Approve** and **Deny** buttons using compact opaque callback tokens (under Telegram's 64-byte `callback_data` limit). Clicking a button answers the callback and edits the message to remove the buttons and show the settled status.

### 4. Email (instance SMTP)

When instance SMTP is configured in `castbot.env`, users can enable email alerts to their account email address.

Configure these optional variables in `/etc/castbot/castbot.env` (or local `castbot.env`):

| Variable | Description |
| --- | --- |
| `CASTBOT_SMTP_HOST` | SMTP server hostname |
| `CASTBOT_SMTP_PORT` | SMTP port (`587` for `starttls`, `465` for `implicit`) |
| `CASTBOT_SMTP_USER` | SMTP username (optional for unauthenticated relays) |
| `CASTBOT_SMTP_PASS` | SMTP password (never printed or logged) |
| `CASTBOT_SMTP_FROM` | Sender address (for example `castbot@example.invalid`) |
| `CASTBOT_SMTP_TLS` | `starttls` (default), `implicit`, or `none` (local test relay only) |

Use **Send test** next to any configured channel to confirm end-to-end delivery.

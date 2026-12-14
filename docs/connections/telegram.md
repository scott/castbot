# Telegram

One chat the owner named. The bot token and the chat id stay in the vault under `TELEGRAM_CONNECTION`. The agent never sees the token and cannot pick a different chat.

Reads: `telegram_read` for recent messages in that chat. A read does not delete messages. Writes, which ask first: `telegram_send` to that chat only. There is no other group, and no admin method.

Reads are always-allow until you change them. Writes stay ask until you change them. Disconnect keeps the vault row and turns the connection off for every agent.

## Inbound webhook routing

In Settings, Connections, you can create a Telegram inbound chat route so incoming messages from allowlisted Telegram user IDs wake an agent and post replies back to the originating chat (optionally replying to the triggering message and preserving forum topic threads).

1. Connect Telegram with your BotFather bot token and chat ID in Settings, Connections.
2. Under Inbound chat routing, add a Telegram route with your target agent, numeric chat ID scope, and comma-separated allowed Telegram user IDs.
3. castbot generates a random 32-byte webhook secret token, stores only its SHA-256 hash, and verifies `X-Telegram-Bot-Api-Secret-Token` on every `POST /hooks/telegram/<routeKey>` request.
4. When `CASTBOT_PUBLIC_URL` is HTTPS and Telegram is connected, click Register webhook to call Telegram's `setWebhook` automatically (or Remove webhook to call `deleteWebhook`).
5. While a Telegram webhook is active, Telegram disables `getUpdates` (HTTP 409 Conflict). The `telegram_read` tool detects active webhook routing and reports that new messages arrive automatically in routed threads instead.

# Inbound chat routing (Slack and Telegram)

Inbound chat routing lets you talk to your CastBot agents directly from Slack or Telegram. Incoming messages wake the target agent if paused, run in a mapped conversation thread inside CastBot, and post the agent's final reply back to Slack or Telegram.

Configure inbound chat routes under **Settings -> Connections -> Inbound chat routing** (`/settings/connections`).

## Prerequisites

1. A public HTTPS `CASTBOT_PUBLIC_URL` reachable by Slack or Telegram servers.
2. The matching bot connected in **Settings -> Connections** (**Slack** or **Telegram**), which CastBot uses to post replies back.

## Slack inbound routes

1. Connect **Slack** in **Settings -> Connections -> Slack**.
2. In your Slack app's **Basic Information** page, copy the **Signing Secret**.
3. Under **Inbound chat routing**, create a Slack route:
   - **Target agent**: The agent that receives messages.
   - **External scope ID** (optional): Restrict to a Slack team ID (`T...`), channel ID (`C...`/`G...`), or `team_id:channel_id`.
   - **Allowed senders**: Comma-separated Slack user IDs (`U...`) permitted to message this agent.
   - **Reply mode**: `Thread` (reply inside the message's thread) or `Channel` (reply in the channel).
   - **Approval policy**: `Wait (10 min)` (pause and alert you in CastBot for write approvals) or `Deny immediately`.
   - **Signing Secret**: Stored encrypted; verified with `X-Slack-Signature` (`v0` HMAC-SHA256) and `X-Slack-Request-Timestamp` (5-minute replay window).
4. Copy the generated webhook URL (`/hooks/slack/<routeKey>`) and paste it into your Slack app under **Event Subscriptions -> Request URL** and (to enable one-click **Approve** / **Deny** buttons on approval alerts) **Interactivity & Shortcuts -> Request URL**. CastBot verifies `X-Slack-Signature` and the 5-minute timestamp window for both Event Subscriptions JSON and Interactive Components form payloads (`block_actions`) before answering Slack's `url_verification` challenge or resolving an approval.
5. Subscribe to `app_mention` bot events (and optionally `message.im` with `im:read` and `im:history` scopes for direct messages).

## Telegram inbound routes

1. Connect **Telegram** in **Settings -> Connections -> Telegram** with your bot token from `@BotFather`.
2. Under **Inbound chat routing**, create a Telegram route choosing the target agent, optional chat scope ID, allowed Telegram user IDs, reply mode, and approval policy.
3. CastBot generates a unique webhook URL (`/hooks/telegram/<routeKey>`) and secret token (`X-Telegram-Bot-Api-Secret-Token`).
4. Click **Register webhook** on the route to call Telegram's `setWebhook` API automatically through the control plane (subscribing to `["message", "callback_query"]` so both chat messages and inline approval button callbacks arrive at `/hooks/telegram/<routeKey>`, requiring HTTPS `CASTBOT_PUBLIC_URL`), or register the URL and secret header manually.

## Managing routes and security

- **Pause or update**: Toggle any route between **Enabled** and **Paused**, edit allowed senders/reply mode/approval policy, or delete the route at any time from **Settings -> Connections**.
- **Sender allowlisting and interactive approval authorization**: Only non-bot messages and interactive **Approve** / **Deny** button callbacks from explicitly allowlisted sender IDs matching the route's scope are accepted. Channel membership alone is never sufficient, every callback is strictly scoped to the route owner's `user_id` and exact-call hash, and settled Slack/Telegram alert messages are updated to remove the buttons.
- **Untrusted origin isolation**: Inbound Slack and Telegram runs are treated as untrusted external ingress. They **cannot** invoke owner-scoped control-plane tools (creating agents, modifying settings, reading account secrets, or delegating to other agents).
- **Ordered delivery**: Outbound replies are queued per conversation so rapid messages deliver in order without colliding.

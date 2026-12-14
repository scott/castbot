# Slack

Channels the bot has joined. The bot token stays in the vault under `SLACK_CONNECTION`. The agent never sees it. This is a bot token, so the agent does not post as the owner.

When `CASTBOT_OAUTH_SLACK_CLIENT_ID`, `CASTBOT_OAUTH_SLACK_CLIENT_SECRET`, and `CASTBOT_PUBLIC_URL` are set, Settings shows Connect. That install requests the bot scopes `channels:read`, `channels:history`, `groups:read`, `groups:history`, `app_mentions:read`, and `chat:write`. It does not request direct messages or a user token by default. A pasted bot token keeps working until the owner connects again. Leave the client pair empty to keep the paste field.

Reads: `slack_list_channels`, `slack_read_channel`, `slack_read_thread`. A call returns at most 20 messages. Writes, which ask first: `slack_post` and `slack_reply`. There is no delete, no admin call, no file upload, and no post to a user id. A private channel is available only after the bot is invited.

Reads are always-allow until you change them. Writes stay ask until you change them. Disconnect keeps the vault row and turns the connection off for every agent.

## Inbound Events API routing

In Settings, Connections, you can create a Slack inbound chat route so mentions (`app_mention`) or direct messages (`message.im`) wake an agent and post the final reply back to the Slack thread or channel.

1. Open your Slack app's Basic Information page and copy the Signing Secret.
2. In castbot, open Settings, Connections, add a Slack inbound route with a target agent, optional Scope ID (team ID `T...`, channel ID `C...`/`G...`, or `team_id:channel_id`), comma-separated allowed Slack user IDs (`U...`), and the Signing Secret.
3. Copy the generated webhook URL (`/hooks/slack/<routeKey>`) and paste it into Event Subscriptions -> Request URL in your Slack app. castbot verifies `X-Slack-Signature` (`v0` HMAC-SHA256) and `X-Slack-Request-Timestamp` (5-minute replay window) before answering the `url_verification` challenge.
4. Subscribe to `app_mention` bot events for channel mentions. If you also want direct messages with the bot, add `im:read` and `im:history` bot scopes and subscribe to `message.im` in your Slack app settings; direct messages are still restricted to your route's allowlisted sender IDs.

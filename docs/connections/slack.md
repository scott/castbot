# Slack

Channels the bot has joined. The bot token stays in the vault under `SLACK_CONNECTION`. The agent never sees it. This is a bot token, so the agent does not post as the owner.

When `CASTBOT_OAUTH_SLACK_CLIENT_ID`, `CASTBOT_OAUTH_SLACK_CLIENT_SECRET`, and `CASTBOT_PUBLIC_URL` are set, Settings shows Connect. That install requests the bot scopes `channels:read`, `channels:history`, `groups:read`, `groups:history`, and `chat:write`. It does not request direct messages or a user token. A pasted bot token keeps working until the owner connects again. Leave the client pair empty to keep the paste field.

Reads: `slack_list_channels`, `slack_read_channel`, `slack_read_thread`. A call returns at most 20 messages. Writes, which ask first: `slack_post` and `slack_reply`. There is no delete, no admin call, no file upload, and no post to a user id. A private channel is available only after the bot is invited.

Reads are always-allow until you change them. Writes stay ask until you change them. Disconnect removes the vault row and turns the connection off for every agent.

# Todoist

Tasks on this account. The token stays in the vault under `TODOIST_CONNECTION`. The agent never sees it.

When `CASTBOT_OAUTH_TODOIST_CLIENT_ID`, `CASTBOT_OAUTH_TODOIST_CLIENT_SECRET`, and `CASTBOT_PUBLIC_URL` are set, Settings shows Connect. The authorize URL requests `data:read_write` only. A pasted API token keeps working until the owner connects again. Leave the client pair empty to keep the paste field.

Every call uses `api.todoist.com` and REST `v2`. Reads: `todoist_list_tasks`, `todoist_get_task`. Writes, which ask first: `todoist_create_task`, `todoist_complete`, and `todoist_comment`. A new task has text only. A comment is on a task. There is no project delete and no sharing.

Reads are always-allow until you change them. Writes stay ask until you change them. Disconnect removes the vault row and turns the connection off for every agent.

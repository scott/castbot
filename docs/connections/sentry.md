# Sentry

Issues in the orgs this token can see. The token stays in the vault under `SENTRY_CONNECTION`. The agent never sees it.

When `CASTBOT_OAUTH_SENTRY_CLIENT_ID`, `CASTBOT_OAUTH_SENTRY_CLIENT_SECRET`, and `CASTBOT_PUBLIC_URL` are set, Settings shows Connect. The authorize URL requests `org:read`, `project:read`, `event:read`, and `event:write`. `event:write` is the resolve scope. It does not request `org:write`, `project:write`, `project:admin`, or `event:admin`. A pasted auth token keeps working until the owner connects again. Leave the client pair empty to keep the paste field.

Reads: `sentry_list_orgs`, `sentry_list_projects`, `sentry_list_issues`, `sentry_get_issue`. The org comes from the list, not from a second field. Writes, which ask first: `sentry_resolve`. There is no delete, no alert rule, and no member admin.

Reads are always-allow until you change them. Writes stay ask until you change them. Disconnect removes the vault row and turns the connection off for every agent.

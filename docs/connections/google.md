# Google

Mail and calendar for one Gmail address. The secret stays in the vault under `GOOGLE_CONNECTION`. The agent never sees it.

When `CASTBOT_OAUTH_GOOGLE_CLIENT_ID`, `CASTBOT_OAUTH_GOOGLE_CLIENT_SECRET`, and `CASTBOT_PUBLIC_URL` are set, Settings shows Connect and hides the app password and the address. The authorize URL requests `gmail.readonly`, `gmail.compose`, `gmail.send`, and `calendar.events`, and it sends `access_type=offline` and `prompt=consent`. It does not send `include_granted_scopes`. An OAuth vault value calls the Gmail and Calendar APIs on `gmail.googleapis.com` and `www.googleapis.com`. It does not open IMAP or SMTP. Leave the client pair empty to keep the paste field.

An app password that is already saved keeps working. That vault value is the address plus the app password. The host speaks IMAP, SMTP, and CalDAV. IMAP uses `imap.gmail.com` on port 993. SMTP uses `smtp.gmail.com` on port 465. Calendar uses `https://apidata.googleusercontent.com`. A generic mail host is not accepted. The agent cannot choose the address. A saved app password still shows as connected.

Reads: `google_list_messages`, `google_get_message`, `google_list_events`. Writes, which ask first: `google_create_draft`, `google_send`, `google_create_event`. Message reads return headers and text, capped around 64 KB. Attachments stay metadata. There is no delete, no sharing change, and no mailbox rule.

Reads are always-allow until you change them. Writes stay ask until you change them. Disconnect removes the vault row and turns the connection off for every agent.

# Google

Mail, calendar, Drive, Docs, and Sheets for one Gmail or Google Workspace account. The secret stays in the vault under `GOOGLE_CONNECTION`. The agent never sees it.

When `CASTBOT_OAUTH_GOOGLE_CLIENT_ID`, `CASTBOT_OAUTH_GOOGLE_CLIENT_SECRET`, and `CASTBOT_PUBLIC_URL` are set, Settings shows Connect and hides the app password and the address. The authorize URL requests `gmail.readonly`, `gmail.compose`, `gmail.send`, `calendar.events`, `drive.readonly`, `drive.file`, and `spreadsheets`, and it sends `access_type=offline` and `prompt=consent`. It does not send `include_granted_scopes`. An OAuth vault value calls the Gmail, Calendar, Drive, Docs, and Sheets APIs on `gmail.googleapis.com`, `www.googleapis.com`, `sheets.googleapis.com`, and `docs.googleapis.com`. It does not open IMAP or SMTP. Leave the client pair empty to keep the paste field.

Existing saved tokens keep working for mail and calendar. If an older OAuth token lacks Drive, Docs, or Sheets scopes (or if the connection only uses a legacy app password), Drive, Docs, and Sheets tool calls return `reconnect` so you can reconnect Google in Settings without leaking raw upstream errors.

An app password that is already saved keeps working for mail and calendar. That vault value is the address plus the app password. The host speaks IMAP, SMTP, and CalDAV. IMAP uses `imap.gmail.com` on port 993. SMTP uses `smtp.gmail.com` on port 465. Calendar uses `https://apidata.googleusercontent.com`. A generic mail host is not accepted. The agent cannot choose the address. A saved app password still shows as connected.

Reads: `google_list_messages`, `google_get_message`, `google_list_events`, `google_drive_list`, `google_drive_read`, `google_sheets_read`. Writes, which ask first with hash-bound host approval: `google_create_draft`, `google_send`, `google_create_event`, `google_drive_create_doc`, `google_sheets_append`, `google_sheets_update`. Message reads, Drive file exports, and Sheets range reads are size- and row-capped (around 64 KB / 200 rows). Attachments and binary Drive files return metadata only. There is no file delete, no sharing or permission mutation, no bulk recursive export, and no mailbox rule.

Reads are always-allow until you change them. Writes stay ask until you change them. Disconnect keeps the vault row and turns the connection off for every agent.

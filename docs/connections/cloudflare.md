# Cloudflare

Zones this token can see. The token stays in the vault under `CLOUDFLARE_CONNECTION`. The agent never sees it. This connection does not create machines.

When `CASTBOT_OAUTH_CLOUDFLARE_CLIENT_ID`, `CASTBOT_OAUTH_CLOUDFLARE_CLIENT_SECRET`, and `CASTBOT_PUBLIC_URL` are set, Settings shows Connect. The authorize URL requests `zone.read`, `dns.read`, `dns.write`, and `cache.purge`. Those are the published scope ids for Zone Read, DNS Read, DNS Write, and Cache Purge. It does not request a Workers scope or an account write. The published scope list has no refresh scope. The operator's client includes the refresh grant. A pasted API token keeps working until the owner connects again. Leave the client pair empty to keep the paste field.

Reads: `cloudflare_list_zones`, `cloudflare_list_dns`, `cloudflare_zone_summary`. Writes, which ask first: `cloudflare_upsert_dns` and `cloudflare_purge_cache`. A DNS write is an A, AAAA, CNAME, or TXT record. A purge names one https URL and does not clear the whole zone. There is no member API, no token create, no billing, and no Workers deploy.

Reads are always-allow until you change them. Writes stay ask until you change them. Disconnect removes the vault row and turns the connection off for every agent.

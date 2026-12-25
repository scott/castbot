# Hosted pages

Agents can create and maintain structured, interactive hosted pages directly inside CastBot, ideal for reports, dashboards, trackers, checklists, tables, and explainers that outgrow a single chat bubble.

## Creating and updating pages

Ask any agent to build a report, dashboard, tracker, or explainer. The agent uses the built-in `pages` skill (`create_page`, `update_page`, `rename_page`, `delete_page`, `list_pages`, `read_page`, `share_page`):

- **Chat cards**: Whenever an agent creates or updates a page, CastBot shows a clean **Page card** right under the reply with a direct **Open** link (`/pages/<token>`).
- **In-place updates**: Ask the agent to revise a page and it calls `update_page` (with optimistic revision checking) rather than creating duplicates.
- **In-app editing**: As the page owner, click **Edit** on any page view (`/pages/<token>`) to modify its title, structured blocks, or sharing settings directly in the browser.
- **Pages library (`/pages`)**: Browse all pages created by your agents under **Yours** plus any pages shared with you by workspace members under **Shared with you**, with one-click **Share** link copy buttons.

## Sharing and visibility levels

Every new page starts private (`only_you`). You (or the agent, only when you explicitly ask) can set one of four visibility levels:

| Visibility | Who can view |
| --- | --- |
| `only_you` | Only you (the page owner) and the agent that created it |
| `workspace` | Any signed-in member of your CastBot workspace |
| `invited` | Specific workspace people and/or agents you select by name |
| `link` | Anyone with the public link (`/p/<token>`) without signing in |

Public links (`/p/<token>`) are read-only, never set anonymous CSRF cookies on GET requests, and enforce CastBot's strict Content Security Policy (no inline scripts or external script execution). Sharing a page inside a group chat does not automatically change its visibility unless you explicitly share it.

## Safe interactive page actions

Hosted page documents (`v: 1`) support an optional declarative `action` block type (up to 6 per page, with up to 8 structured `text`, `select`, or `checkbox` fields) without allowing arbitrary HTML or JavaScript:

- **Server-rendered forms**: Actions render as plain HTML forms posting to `/pages/<token>/action/<actionId>` under CastBot's strict CSP and CSRF protection, returning inline htmx confirmation and a deep link to the resulting thread or routine run.
- **Targets**: Each action targets either the owning agent (`target: "agent"` with a fixed prompt template and validated field values) or a linked routine on that agent (`target: "routine"` with `routine_id`).
- **Public links stay read-only**: Unauthenticated `/p/<token>` links never render or execute action blocks and never set anonymous CSRF cookies.
- **Owner and opt-in member authorization**: By default, only the page owner can invoke actions. In the page's **Edit page** drawer, the owner can inspect all configured action blocks and optionally check **Allow permitted workspace members to run page actions**. Non-owner invocations run as untrusted/shared turns (`page_action_member`) and cannot call owner-scoped control-plane tools.
- **Validation and rate limits**: Field schemas, lengths, select options, and per-page rate limits (10 invocations per minute per user) are enforced strictly on the server.

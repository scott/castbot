# Collaboration, groups, and workspaces

CastBot supports multi-agent workflows, agent-to-agent delegation, shared group chats, sidebar organization, and multi-user workspaces.

## Delegation and handoffs

When **Can delegate** is turned on for an agent (enabled by default on the `CastBot` personal assistant), CastBot appends a roster of the other agents on your account to its prompt along with handoff instructions.

- **Direct delegation**: An agent can hand a task to one specialist agent in a direct message, wait for its reply, and report back to you in its own words.
- **Multi-agent delegation**: An agent can open or use a group chat to coordinate two or more specialist agents together.
- **Security boundary**: Delegation is only allowed on turns authored by the agent's owner. Shared-bot grantee turns, multi-human group turns, and external webhook/Slack/Telegram runs cannot invoke delegation or owner-scoped control-plane tools.

## Group chats

Create a group from `/groups/new` (or ask an agent using `create_group`) with two or more agents and optional workspace people:

- **Mentions**: Mention a specific agent with `@Name` when you want that agent to respond.
- **Emoji replies**: Click the emoji icon next to the copy button on any agent's message in a group to send a quick emoji reply addressed to that agent (`@Name`), and agents can attach emoji reactions (such as thumbs up) directly onto group messages.
- **Managing groups**: Rename the group, add or remove agents and people, pin the group, move it into a custom sidebar section, or delete it from the group panel or via the `groups` agent skill.
- **Live updates**: Group feeds stream new replies live and update sidebar badges automatically.

## Sidebar organization

Keep your sidebar tidy as your agent roster grows:

- **Pinned section**: Pin frequently used agents or groups so they stay at the top.
- **Custom sections**: Click the `...` menu on the **Agents** heading to add custom sections (for example `Ops`, `Research`, or `Clients`), rename or remove them, and fold/unfold any section.
- **Moving items**: Move agents and groups between sections from their settings, or ask an agent directly (`create_section`, `move_agents`, `place_group`).

## Multi-user workspaces and sharing

A CastBot instance supports multiple people inside a workspace:

1. **Roles**: The first account created is the **Owner**. Owners can invite additional **Members** (or promote/demote roles) under **Settings -> People**.
2. **Invites**: Generate a single-use invite link (`/invite/<token>`) from **Settings -> People**. You can revoke pending invites or issue a new sign-in link for an existing member.
3. **Isolation**: Each member gets their own agents, encrypted secrets vault, connections, notifications, and machines. One user can never read or modify another user's private agents, threads, files, or secrets.
4. **Sharing an agent**: Owners can share specific agents with selected workspace members from the agent's **Share** panel. Shared bots appear in the recipient's sidebar where they can chat with them, pin them, or place them into sections. Recipients cannot edit the bot's machine, secrets, or owner settings, and grantee turns cannot call owner-scoped tools.
5. **Shared workspace knowledge**: Any active workspace member can create and search shared knowledge notes in the **Memory -> Shared** panel tab. Every agent in the workspace can read those notes via `list_knowledge`, `search_knowledge`, and `read_knowledge`. Only the note's creator or a workspace owner can edit or delete an existing shared note, and another workspace can never read or modify it.
6. **Removing a member**: Removing a member revokes their access immediately and transfers ownership of their bots to the owner who removed them.

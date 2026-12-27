# Browser and computer

CastBot agents can browse the web interactively and, on Large machines, use a full graphical Linux desktop while letting you watch live and take over whenever a login, 2FA code, passkey, or captcha appears.

## Tiers: Medium browser vs Large computer

Nothing starts at boot, so an agent that never opens a browser spends zero extra memory.

| Machine tier | Session type | What runs inside the guest | UI panel tab |
| --- | --- | --- | --- |
| **Small** (1 vCPU, 2 GiB) | Unavailable | `desktop_open` refuses and does not start a browser | Hidden |
| **Medium** (2 vCPU, 4 GiB) | Lightweight **Browser** | Chromium on Xvfb (1280x800) with no desktop environment overhead | **Browser** |
| **Large** (8 vCPU, 16 GiB) | Full **Computer** | Xfce desktop on Xvfb (1280x800) with Chromium, terminal, and file manager | **Computer** |

If an agent is on a Small MicroVM, use **Upgrade size** on its **Machine** panel to move it to Medium or Large while preserving memory and workspace files. On Docker hosts, Browser and Computer availability follows effective container memory (your memory limit, or host RAM when left blank for shared host resources): at least 3 GiB enables **Browser**, and at least 8 GiB enables full **Computer**. Adjust limits anytime from **Resource limits** on the **Machine** panel.

## How the agent drives the browser

Agents interact with the browser through the `computer` skill (`castbot-mcp desktop`):

1. `desktop_open`: Starts the browser or desktop session if not already running.
2. `desktop_goto`: Navigates to a public `http://` or `https://` URL (loopback, cloud metadata, private network, and `.local`/`.internal` targets are blocked). **Always asks for approval** first and shows the target address on the approval card.
3. `desktop_snapshot`: Reads the current page as a structured list of interactive controls with refs such as `e1`, `e2`. Password, one-time code, payment, and secret fields are listed without their values, and `desktop_snapshot` is blocked while you hold control.
4. `desktop_click`, `desktop_type`, `desktop_key`, `desktop_scroll`: Interact with controls by ref (allowed after `desktop_goto`, blocked while you hold control).
5. `desktop_handback`: Hands control to you and pauses agent interaction whenever a password, one-time code, captcha, or passkey is needed.

Browser cookies and profile data persist under `/app/.local/share/castbot-desktop` (preserved across pause/wake and Replace machine). Browser downloads land in `workspace/downloads` and appear automatically in the agent's **Files** panel.

## Taking control and handback

Open the **Browser** or **Computer** tab in the agent panel to view the live 1280x800 screen stream (proxied through the control plane; your browser never connects directly to the machine URL).

- **Take control**: Locks out agent pointer, keyboard, and snapshot calls so you can click, type, and complete logins directly on the live screen. Frames and keystrokes are never written to transcripts or logs.
- **Handback card**: When the agent calls `desktop_handback`, CastBot posts a card in the chat (`The browser is yours` or `The computer is yours`) with direct links to open the panel and click **Give back** when you are done.
- **Do not paste passwords in chat**: Always use **Take control** to enter passwords, 2FA codes, or passkeys directly in the browser. Use masked secret cards (`request_secret`) for API keys.

## Redacted vision snapshots

By default, agents read pages strictly through structured DOM snapshots (`desktop_snapshot`) and never receive raw screenshots.

For pages that DOM snapshots cannot read well (such as charts, canvas apps, or PDFs), you can opt in to **Redacted vision snapshots** on the agent's Browser/Computer panel (`POST /agents/{id}/desktop/vision`):

- Off by default per agent.
- When enabled, the agent can call `desktop_vision_snapshot`.
- Every `desktop_vision_snapshot` call requires explicit approval before capture.
- Before the image is captured, CastBot automatically masks password fields, one-time code inputs, and payment card inputs so sensitive values are not exposed to the model.

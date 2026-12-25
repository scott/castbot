# Machines

Every agent runs on its own isolated machine managed through CastBot's `AgentHost` interface. Machines keep agent memory, workspace files, and packages installed under `/app/.local` across pause and wake cycles.

## Supported machine host backends

CastBot supports two real machine host backends, which can be enabled individually or together on the same control plane, plus a local echo mode for UI development:

| Backend | Configuration | Best for |
| --- | --- | --- |
| **DigitalOcean MicroVMs** | `CASTBOT_HOST=digitalocean` (default), `CASTBOT_DO_TOKEN`, `CASTBOT_IMAGE`, `CASTBOT_PUBLIC_URL` (https) | Hosted multi-agent deployments with cloud MicroVMs and metered sizing |
| **Local Docker** | `CASTBOT_HOST=docker`, `CASTBOT_IMAGE` (no DO token or public HTTPS URL required) | Laptops, workstations, homelabs, and self-hosted single-server Docker hosts |
| **Both (mixed per agent)** | `CASTBOT_HOST=both`, `CASTBOT_DO_TOKEN`, `CASTBOT_IMAGE`, `CASTBOT_PUBLIC_URL` (https), and local Docker | Mixing local control-plane Docker containers and cloud DigitalOcean MicroVMs on the same account |
| **Dev Echo** | `CASTBOT_DEV_ECHO=1` (refused on public HTTPS hosts) | Local UI testing without containers or model calls |

### Choosing a host per agent

When `CASTBOT_HOST=both` is configured, CastBot attaches both the DigitalOcean MicroVM host and the local Docker host simultaneously. Users choose whether each new agent runs on a **MicroVM (DigitalOcean)** or a **Docker container (this server)** in the **Machine** section of the **Advanced** new-agent form (`/new-agent?advanced=1`) or when editing a setup card on `/new-agent`. Each agent remembers its host backend permanently and routes all lifecycle operations (start, pause, wake, refresh, resize, replace, rollback, files, memory, desktop, and Cast CLI) to that backend.

### Docker host options

When `CASTBOT_HOST=docker` or `CASTBOT_HOST=both`, CastBot runs Docker agents in isolated containers attached to a dedicated bridge network (`CASTBOT_DOCKER_NETWORK`, default `castbot-agents`) and exposes an internal TLS control-plane listener (`CASTBOT_DOCKER_CONTROL_PORT`, default `8443`) for castlet callbacks. If `CASTBOT_IMAGE` is not yet present locally, CastBot pulls it automatically before starting a container. On Linux hosts running UFW or another host firewall with default-deny inbound rules, allow `CASTBOT_DOCKER_CONTROL_PORT/tcp` on Docker bridge interfaces (`docker0` and `br-+`) so containers can reach the control plane without exposing that port externally (`scripts/install.sh` configures these UFW rules automatically).

- **Flexible resources**: Docker hosts detect local CPU and RAM capacity from Docker Engine (`GET /info`) and default new containers to **Shared host** (no artificial CPU or RAM cap). On the create card and the **Machine** panel, you can set any CPU limit (vCPU) and memory limit (GiB) up to the host's capacity, or leave either blank for shared host resources.
- **In-place resize**: Changing resource limits on a Docker agent recreates the container on its existing named volumes (`/app/agent`, `/app/.local`, `/app/.castlet`) in place without copying archives or losing installed packages. You can raise, lower, or remove limits while running or paused.
- `CASTBOT_DOCKER_SOCKET`: Path or URI to the Docker daemon socket (default `/var/run/docker.sock`; set for Colima or rootless Docker).
- `CASTBOT_DOCKER_PAUSE_MODE`: Idle behavior, `stop` (default, frees RAM) or `pause` (cgroups freeze).
- `CASTBOT_DOCKER_HOST_ADDR`: Hostname containers use to reach the control plane (default `host.docker.internal`).

## Machine sizes

On **DigitalOcean MicroVM** hosts, choose a fixed machine size when creating an agent or upgrade later from the **Machine** panel:

| Size | Spec | Capabilities |
| --- | --- | --- |
| **Small** (`1:2048`) | 1 vCPU, 2 GiB RAM | Standard coding, shell, MCP connections, routines, and hosted pages |
| **Medium** (`2:4096`) | 2 vCPU, 4 GiB RAM | Everything in Small plus lightweight **Browser** sessions (`desktop_open`) |
| **Large** (`8:16384`) | 8 vCPU, 16 GiB RAM | Everything in Medium plus full Linux **Computer** desktop (Xfce + Chromium + terminal + file manager) |

A MicroVM cannot change size in place. Clicking **Upgrade size** on the Machine panel starts a new MicroVM at the larger size, streams memory, workspace files, and `/app/.local` across, and removes the old machine only after the new one is healthy. On Docker hosts, use **Resource limits** on the Machine panel to raise, lower, or remove CPU and memory caps in place.

## Lifecycle: start, pause, wake, refresh

- **Start**: Draft agents have no machine until you click **Start** (in chat or the Machine panel). On the first healthy start, the agent pulls its bundle and secrets and sends a one-time greeting if configured.
- **Auto-pause**: Running machines pause automatically after their configured idle timeout (default 15 minutes / 900 seconds). You can also pause manually from the Machine panel or via the `pause_machine` agent tool.
- **Wake**: Sending a chat message, clicking **Wake**, triggering a scheduled routine, or receiving an inbound webhook or chat route automatically wakes a paused machine. Opening a paused agent's chat can also resume it cleanly.
- **Refresh**: Checks live state against the host backend without waking a paused machine.
- **Delete**: Requires typing the exact agent name to confirm. Deleting removes both the agent and its machine permanently.

## Replace machine and Rollback runtime

Every agent stays on the runtime image tag it was created with until you choose to update it.

1. **Replace machine** (`/agents/{id}/machine/replace`): Starts a fresh machine on the current `CASTBOT_IMAGE`, streams one archive containing `memory/`, `workspace/`, and `/app/.local` (preserving file modes and symlinks), verifies health, and deletes the old machine. Chat is temporarily paused during the move. If reading the old machine fails, CastBot aborts safely and leaves the old machine untouched.
2. **What is kept**: Agent settings, instructions, model, secrets, all chats (including Cast CLI threads), approvals, audit log, `memory/`, `workspace/`, and `/app/.local` (when both guests support archive transfer).
3. **What is lost**: System files outside `workspace/` and `/app/.local`, tool-result payloads in past chats (the agent receives recent chat as plain text), the Cast CLI token registration (re-run **Add to Cast CLI**), and machine logs.
4. **Roll back runtime**: After a memory-copying replace, CastBot saves the previous runtime tag for **7 days** so you can roll back the same way if a new image causes trouble.

## Machine usage estimates and history

On DigitalOcean hosts, the Machine panel displays an estimated monthly cost (running time at the chosen size plus paused disk). This is an estimate, not a bill. The **Machine history** timeline records every create, wake, pause, replace, resize, and rollback event.

See also [Admin CLI](admin.md) for host-side `replace-machine` and `rollback-runtime`, and [Coding runtime image](runtime.md) for what is inside the machine image.

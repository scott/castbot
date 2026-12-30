# Install

`scripts/install.sh` installs the castbot control plane on a new host and creates the first agent. It is the first-time path. Later updates still use `scripts/deploy.sh` from a laptop.

On the host, as root:

```
curl -fsSL https://raw.githubusercontent.com/scott/castbot/main/scripts/install.sh | bash
```

The script reads prompts from the terminal, so the pipe is safe. Each question explains what it is for. It asks for an email, a display name, and a password of 12 to 1024 characters on one line. It then asks for an optional public hostname. A hostname installs a reverse proxy, opens ports 80 and 443, and sets `CASTBOT_PUBLIC_URL` to `https://` that name. Do not include a scheme or a port. Point the DNS A record at the host, and leave that record unproxied, before the proxy can obtain a certificate. The script reloads the proxy after writing its config. It prints success only after `https://<hostname>/login` answers with a valid certificate. Without a hostname, castbot listens on `127.0.0.1:8080` only. Tunnel that port and open `http://127.0.0.1:8080/login`.

The machine host is optional. The prompt says Machine host. It is where agent machines run. DigitalOcean, Docker (this host), and Both (DigitalOcean + Docker) are supported. Choosing DigitalOcean asks for a DigitalOcean API token, which is a personal access token that can manage machines. The token is stored in the env file and is not printed. Choosing Docker (this host) runs agent containers locally with Docker, works with or without a public hostname, installs Docker if it is missing on Debian/Ubuntu, adds the `castbot` service user to the `docker` group when that group exists, and pre-pulls the configured runtime image if it is not already local. Choosing Both enables DigitalOcean MicroVMs and local Docker containers together so you can pick either host per agent in the Advanced new-agent form. Press Enter to skip. The site still runs, and agent machines stay off. Sign-in uses the email and password. Two-factor can be turned on later in Settings.

The model provider is optional. The prompt says Model provider. It lists OpenRouter, DigitalOcean, OpenAI, Anthropic, Google Gemini, xAI, and OpenCode Go. Paste a key for the one you choose. Choosing DigitalOcean there asks for a model access key. That key is separate from the API token on the machine host screen. After the program is installed, the installer lists the models that key can use. Press Enter to use the first model, or enter a number or a model id. The key is stored in the vault and is not printed. It is not written to the env file. Press Enter at the model provider prompt to skip and add a key later in Settings.

## What it creates

| Path | Role |
| --- | --- |
| `/opt/castbot/bin/castbot` | Symlink to the live release |
| `/opt/castbot/releases/<sha>/castbot` | The control-plane binary |
| `/opt/castbot/RELEASE` | The live commit |
| `/opt/castbot/VERSION` | The live version. A tagged release is `MAJOR.MINOR.PATCH`. Any other commit is `0.0.0` plus that commit. |
| `/opt/castbot/data/castbot.db` | The SQLite database |
| `/etc/castbot/castbot.env` | Server env file, mode 0600, owner `castbot` |
| `/etc/systemd/system/castbot.service` | The service |
| `/etc/caddy/Caddyfile` | Present only when a public hostname is set |

The service runs as `castbot` and reads `CASTBOT_ENV_FILE=/etc/castbot/castbot.env`. The session key and the secrets key are generated in that file. They are not printed. When `CASTBOT_HOST=docker` or `CASTBOT_HOST=both` is selected (with or without a public hostname), or when a DigitalOcean token and a public hostname are both set, a release install writes `CASTBOT_IMAGE` from the signed release. A source install writes the newest public tag whose guest inputs match the installed commit. Set `CASTBOT_IMAGE` before that run to use a different image. Otherwise, the image is left unset and the machine host stays off. The service still answers on `/login`. A public hostname without a token still installs the proxy and sets `CASTBOT_PUBLIC_URL`. A second run keeps the session keys. If that run adds a hostname, a machine host, a token, Docker settings, or an image that the file does not have yet, it appends those lines and does not print them. A source install stops before it writes the env file when no published image matches.

The script also installs `sqlite3`, `fail2ban`, and, when a hostname is set, `caddy`. When a hostname is set, it allows the current SSH port plus ports 80 and 443, then enables the firewall. When `CASTBOT_HOST=docker` or `CASTBOT_HOST=both` is active and UFW is enabled, it also allows the Docker control-plane port (`CASTBOT_DOCKER_CONTROL_PORT`, default `8443/tcp`) on Docker bridge interfaces (`docker0` and `br-+`) only, leaving that port blocked from external interfaces. It writes `/etc/caddy/Caddyfile`, validates that file when `caddy` is installed, enables caddy, and reloads it. The package starts caddy with its default config, so a reload is required on the first run and on a later run. The install then checks `http://127.0.0.1:8080/login` and `https://<hostname>/login`. The https check retries for about 90 seconds and requires a valid certificate. Set `CASTBOT_HTTPS_WAIT_SECONDS` to change that wait. If https does not come up, the script exits with an error and does not print the success line. Check that the DNS A record points at this host and is not proxied, that ports 80 and 443 are open, and run `journalctl -u caddy`. By default it downloads the latest signed release for this machine and does not install Go. Set `CASTBOT_REF` to a version tag such as `v0.20261124.1` to download that release. Set `CASTBOT_REF` to `main`, or to any other git ref, to clone and build. A source build installs Go `go1.27.5` under `/usr/local/go` only when `go version` is not already that release. A later run replaces the binary and keeps the env file. It reloads systemd, stops the service for the account commands, then starts it again.

## The first agent

After the account exists, the script runs `castbot create-assistant`. That command creates one agent named CastBot in the pinned section when the account has no agents yet.

CastBot is a personal assistant for the owner and an expert on this product. Delegation is on, so CastBot can message the other agents on the account and hand them work. Write tools ask before they run. Read tools are allowed. The agent stays in draft until its machine is started. When the installer saved a model key, that model is stored on CastBot and the first chat line says to start the machine. Otherwise the first chat line says to add a key and start the machine. The machine says hello once, on the first healthy start. A later run does not change the model on an existing CastBot.

A second run does not rewrite CastBot. If the account already has other agents and no CastBot, the command stops and leaves those agents alone.

## Non-interactive

Set these in the environment when there is no terminal. `CASTBOT_INSTALL_NONINTERACTIVE=1` forces that path even on a terminal.

| Setting | Role |
| --- | --- |
| `CASTBOT_ADMIN_EMAIL` | First account email |
| `CASTBOT_ADMIN_NAME` | Display name |
| `CASTBOT_ADMIN_PASSWORD` | Password, 12 to 1024 characters |
| `CASTBOT_PUBLIC_HOST` | Optional hostname, without a scheme |
| `CASTBOT_HOST` | Optional machine host backend: `digitalocean` (default), `docker`, or `both` (choose per agent) |
| `CASTBOT_DO_TOKEN` | Optional DigitalOcean API token for cloud agent machines |
| `CASTBOT_DOCKER_SOCKET` | Optional Docker daemon socket path or URI when `CASTBOT_HOST=docker` or `both` (default `/var/run/docker.sock`) |
| `CASTBOT_DOCKER_NETWORK` | Optional Docker bridge network name when `CASTBOT_HOST=docker` or `both` (default `castbot-agents`) |
| `CASTBOT_DOCKER_CONTROL_PORT` | Optional control-plane port reachable by local containers (default `8443`) |
| `CASTBOT_DOCKER_PAUSE_MODE` | Optional idle behavior for Docker containers: `stop` (default) or `pause` |
| `CASTBOT_MODEL_PROVIDER` | Optional inference provider id. Set with the key and the model, or leave all three unset |
| `CASTBOT_MODEL_KEY` | Optional model key for that provider. Stored in the vault. Not printed and not written to the env file |
| `CASTBOT_MODEL` | Model id from that provider, such as `xai/grok-4.7` |
| `CASTBOT_IMAGE` | Runtime image override. Unset uses the signed release image, or the matching public tag for a source build, when Docker is chosen or when a DigitalOcean token and a hostname are both set |
| `CASTBOT_REF` | Unset downloads the latest signed release. A version tag such as `v0.20261124.1` downloads that release. Any other git ref is cloned and built |
| `CASTBOT_WORKSPACE` | Workspace name. The default is `Personal` |
| `CASTBOT_HTTPS_WAIT_SECONDS` | Seconds to wait for https when a hostname is set. The default is 90 |

The script refuses to run under `bash -x`, because a trace would print the password and the generated keys. It does not print `CASTBOT_DO_TOKEN`, `CASTBOT_MODEL_KEY`, `CASTBOT_SESSION_KEY`, or `CASTBOT_SECRETS_KEY`. A partial model setting stops the install before it changes the host. When all three model settings are present, the script checks the provider and that the model id starts with that provider. It does not ask the provider for a list.

The runtime image is not built on the host. `docs/runtime.md` names the public tag, and `docs/DEPLOY.md` covers later updates.

## Local / laptop Docker quickstart

You can run castbot and its agent containers on a laptop or workstation using Docker Desktop (macOS or Windows), Linux Docker Engine, or Colima. Published runtime images at `ghcr.io/scott/castbot-runtime:<sha>` are multi-arch (`linux/amd64` and `linux/arm64`), so they run natively on both Intel/AMD and Apple Silicon / ARM64 hosts.

1. Make sure Docker is running (`docker info` succeeds). When using Colima or a non-default socket, set `CASTBOT_DOCKER_SOCKET` (or `DOCKER_HOST`) to that socket path.
2. Create `castbot.env` with two distinct 64-hex keys and enable the Docker host backend:

```bash
cat > castbot.env <<EOF
CASTBOT_SESSION_KEY=$(openssl rand -hex 32)
CASTBOT_SECRETS_KEY=$(openssl rand -hex 32)
CASTBOT_ADDR=127.0.0.1:8080
CASTBOT_DB=data/castbot.db
CASTBOT_HOST=docker
CASTBOT_IMAGE=ghcr.io/scott/castbot-runtime:$(git rev-parse HEAD)
EOF
chmod 0600 castbot.env
```

To pick the newest published tag matching your checkout, run `scripts/runtime-image.sh select "$(git rev-parse HEAD)"`. To build the runtime image locally instead of pulling from GHCR, run `scripts/runtime-image.sh build --tag castbot-runtime:local` and set `CASTBOT_IMAGE=castbot-runtime:local`.

3. Optional: to use local models served by Ollama on the same machine, add `OLLAMA_BASE_URL=http://127.0.0.1:11434` to your environment (or `castbot.env`) before starting castbot. No cloud model API key is required for `ollama/<model>` models.
4. Create the first account and start castbot:

```bash
go run ./cmd/castbot create-user --email you@example.com --name "Your Name"
go run ./cmd/castbot create-assistant --email you@example.com
go run ./cmd/castbot serve
```

Open `http://127.0.0.1:8080/login` and sign in. No public hostname or DigitalOcean token is needed when `CASTBOT_HOST=docker`.

## Local development and Dev Echo mode

If you want to work on the CastBot web UI locally without Docker containers, MicroVMs, or model API keys:

1. Copy `castbot.env.example` to `castbot.env`, generate two distinct 64-hex keys with `openssl rand -hex 32`, and run `chmod 0600 castbot.env`.
2. Add `CASTBOT_DEV_ECHO=1` to `castbot.env` (startup refuses this flag if `CASTBOT_PUBLIC_URL` is a non-localhost `https://` URL).
3. Create a user, optionally seed demo agents, and start the server:

```bash
go run ./cmd/castbot create-user --email you@example.com --name "Your Name"
go run ./cmd/castbot seed-demo --email you@example.com
go run ./cmd/castbot serve
```

## Server environment file (`castbot.env`)

`castbot` reads `CASTBOT_ENV_FILE` (default `castbot.env`, mode `0600` or `0640`). `CASTBOT_SESSION_KEY` and `CASTBOT_SECRETS_KEY` are read strictly from this file and never from the process environment.

| Variable | Role |
| --- | --- |
| `CASTBOT_SESSION_KEY` | Required 64-hex key for signing browser sessions |
| `CASTBOT_SECRETS_KEY` | Required 64-hex key (distinct from session key) for NaCl secretbox vault encryption |
| `CASTBOT_ADDR` | HTTP listen address (default `127.0.0.1:8080`) |
| `CASTBOT_DB` | SQLite database path (default `data/castbot.db`) |
| `CASTBOT_PUBLIC_URL` | Public `https://` URL used for OAuth callbacks, webhooks, and MicroVM callbacks |
| `CASTBOT_HOST` | Machine backend: `digitalocean` (default), `docker`, or `both` (choose per agent) |
| `CASTBOT_DO_TOKEN` | DigitalOcean API token when `CASTBOT_HOST=digitalocean` or `both` |
| `CASTBOT_IMAGE` | Shared runtime container image for all agent machines |
| `CASTBOT_DOCKER_SOCKET` | Docker socket path/URI when `CASTBOT_HOST=docker` or `both` (default `/var/run/docker.sock`) |
| `CASTBOT_DOCKER_NETWORK` | Docker bridge network name (default `castbot-agents`) |
| `CASTBOT_DOCKER_CONTROL_ADDR` | Internal TLS control-plane bind address for containers (default `0.0.0.0:8443`) |
| `CASTBOT_DOCKER_CONTROL_PORT` | Internal TLS port containers connect to (default `8443`) |
| `CASTBOT_DOCKER_PAUSE_MODE` | Idle container action: `stop` (default) or `pause` |
| `CASTBOT_DOCKER_HOST_ADDR` | Hostname containers use to reach control plane (default `host.docker.internal`) |
| `CASTBOT_RUNTIME_URL` | Optional explicit external runtime URL override |
| `CASTBOT_DEV_ECHO` | Set to `1` for local echo runtime (localhost only) |
| `CASTBOT_UPDATE_MODE` | Optional self-update policy override: `prompt`, `auto`, or `off` |
| `CASTBOT_TRUSTED_PROXIES` | Comma-separated reverse proxy IPs or CIDRs |
| `CASTBOT_ALLOW_WIDE_PROXIES` | Set to `1` to permit proxy prefixes wider than `/8` (IPv4) or `/32` (IPv6) |
| `CASTBOT_OAUTH_<ID>_CLIENT_ID` / `_CLIENT_SECRET` | Optional OAuth client pair for catalog connections (`GITHUB`, `DIGITALOCEAN`, `GOOGLE`, `SLACK`, `NOTION`, `LINEAR`, `TODOIST`, `SENTRY`, `CLOUDFLARE`) |
| `CASTBOT_SMTP_HOST`, `_PORT`, `_USER`, `_PASS`, `_FROM`, `_TLS` | Optional instance SMTP settings for email notifications (`starttls`, `implicit`, or `none`) |
| `CASTBOT_WHISPER_URL` | Optional local OpenAI-compatible Whisper endpoint URL (for example `http://127.0.0.1:8085`) used as a server-proxied fallback for composer voice dictation |
| `CASTBOT_LOG_FORMAT` | Optional server log format on stderr: `text` (default) or `json` for structured JSON log shippers |
| `CASTBOT_LOG_LEVEL` | Optional minimum server log level: `debug`, `info` (default), `warn`, or `error` |
| `OLLAMA_BASE_URL` | Optional local Ollama server URL (for example `http://127.0.0.1:11434`) |

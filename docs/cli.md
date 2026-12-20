# Cast CLI access

castbot can mint a per-agent token so you can chat with a castbot-managed agent from your terminal using the Cast CLI (`cast connect`).

The token is shown once, on the agent's **Machine** tab, inside a JSON import blob. castbot stores only a hash of the token and never hands out a cloud token.

## Requirements

- **Host backend:** Cast CLI import currently supports **DigitalOcean MicroVM** machines (`provider: "microvm"`, `https://*.microvm.ondigitalocean.com`). Agents running on the local Docker host backend emit `"provider": "docker"` with a loopback address, which `cast import` rejects.
- **Cast CLI version:** `cast import` was merged into Cast CLI `main` in `scott/castagent#426` (after `v2.8.1`). Run `cast import --help` to check whether your installed `cast` binary includes it.
- **Cloud token in your shell:** Export `DIGITALOCEAN_ACCESS_TOKEN` in your local environment before running `cast connect`. Cast CLI uses your own cloud token for MicroVM edge auth and the imported token for agent auth.

## Import blob format

The blob `name` is a CLI-safe slug (`[A-Za-z0-9][A-Za-z0-9-]*`) saved on the first export. It stays fixed even if you rename the agent. `display_name` is the agent name shown in castbot. The blob also includes `agent_id`, the machine `url`, `provider` (`microvm`), and the one-time `token`. The **Machine** tab displays the **CLI name** to pass to `cast connect`.

## Quickstart with `cast import`

1. Open the agent in castbot, go to the **Machine** tab, and click **Add to Cast CLI**.
2. Copy the one-time JSON import blob (it is not shown again) and note the **CLI name**.
3. Pipe the JSON blob into `cast import`:

```sh
# macOS (after copying the JSON blob)
pbpaste | cast import

# Linux or any shell
cast import <<'EOF'
<paste JSON blob here>
EOF
```

4. Export your DigitalOcean API token and connect:

```sh
export DIGITALOCEAN_ACCESS_TOKEN="<your-digitalocean-token>"
cast connect <cli-name>
```

`cast import` validates the machine URL (`https://*.microvm.ondigitalocean.com`), writes a local `deployments` row with `managed_by` set to `castbot`, and saves the raw token in your local keychain (or `~/.cast/tokens/deployments/<id>.token`).

Importing the same agent again replaces that local row. Use that after rotating a token or replacing a machine.

## How CLI chats appear in castbot

- Every accepted CLI turn is journaled on the machine and synced back to castbot (pushed live and also pulled on later contact; a paused machine is not woken just to sync).
- Each CLI session appears as its own **Cast CLI** thread on the agent in castbot. Sending a web message in that thread reuses the same session.
- Tool approval requests raised during a CLI turn appear read-only in that thread.
- A CLI turn does not hold a guest reload. castbot sees a CLI turn only after it is journaled, so a reload can cut a turn that is still running on the machine.

## Managing tokens and machine lifecycle

- **Limits:** Each active agent can hold up to 10 CLI tokens, and minting is limited to 5 tokens per minute.
- **Revoking a token:** Click **Revoke** next to the token on the **Machine** tab. Revocation is immediate when the machine is reachable; otherwise it takes effect within 30 seconds.
- **Rotating a token:** Revoke the old token, click **Add to Cast CLI**, and pipe the new blob into `cast import`.
- **Replacing a machine:** Replacing a machine clears CLI token registrations on the machine. Re-run **Add to Cast CLI** and `cast import` afterward.
- **Removing the local entry:** Run `cast import --remove <cli-name>` to delete only the local row and token on your computer. Removing the local row does not delete the machine.
- **Lifecycle ownership:** castbot owns the machine lifecycle. A Cast CLI build that includes `scott/castagent#426` refuses `cast shutdown` and `cast upgrade` for a castbot-managed row. Pause, wake, replace, or delete the machine from the castbot **Machine** tab.

## Manual setup on older Cast CLI builds

If you are using a Cast CLI release published before `scott/castagent#426` (such as `v2.8.1`), `cast import` is not included yet. Build Cast CLI from `main` or write the local row by hand:

1. Copy the blob when it is shown. It is not stored.
2. Hash the token with SHA-256 and keep the hex digest.
3. Pick a 6 character deployment id made of `a-z` and `0-9`.
4. In the local database, add a row to `deployments` with that id, the blob `name`, provider `microvm`, the machine URL, and the hash. Do not set a `managed_by` column. Older Cast builds do not have that column.
5. Save the raw token at `~/.cast/tokens/deployments/<id>.token` with mode `0600`, or through the CLI keychain under that deployment id.
6. Put `{"authMode":"dual","managedBy":"castbot","agentId":"<agent id>"}` in `volume_config`. On older Cast builds, `managedBy` lives only there.

Set `DIGITALOCEAN_ACCESS_TOKEN` in your shell and run `cast connect <cli-name>` to use that row. castbot never writes your cloud token.

An unpatched Cast does not refuse `cast shutdown` or `cast upgrade`. That warning is the only guard. Do not run those commands on a castbot-managed agent. castbot owns the machine lifecycle. Removing the local row does not delete the machine. Delete the machine from the castbot machine page.

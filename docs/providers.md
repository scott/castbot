# Provider keys

A saved model id, such as `digitalocean/deepseek-3.2`, is written into the agent bundle as `brain.model`. The key is not written into that file.

The model picker lists a provider only when this user has a key for it, from the vault or from the server environment. It then loads that provider's current chat models. The page shows ids and labels. It does not show the key. If the provider cannot be reached, the picker uses the ids saved in the manifest. A saved id that is no longer listed stays selected, and saving that same id is allowed. A different id that is not listed is rejected.

The control plane reads one environment variable per provider. The name is `CASTBOT_PROVIDER_KEY_` plus the provider id in uppercase, with hyphens turned into underscores. For the digitalocean provider that is `CASTBOT_PROVIDER_KEY_DIGITALOCEAN`. For openai-api it is `CASTBOT_PROVIDER_KEY_OPENAI_API`. For opencode-go it is `CASTBOT_PROVIDER_KEY_OPENCODE_GO`.

A machine that is running the current image does not receive the provider key. castlet asks for secrets with `X-Castbot-Model-Proxy: 1`, and the response leaves the key out. After that header has been seen for a machine, later secret reads leave the key out too, until that machine is replaced. The header is recorded on the machine that presented the token. A token that is not bound to one machine is recorded on every live machine for that agent, which is correct only when the agent has exactly one live machine row. The runtime is pointed at castlet's loopback forwarder with a per-boot placeholder. The placeholder is not a provider key and is not given to commands. The runtime may present it as the bearer token or as the provider key header it already sends. The forwarder accepts either, does not send the placeholder upstream, and accepts a caller only when the placeholder matches and the caller is the runtime user. The host checks the machine token, checks that the call is for that agent's model, limits how often that agent can call and how many of its calls can be in flight, and adds the key there. The key is not written to the response, the page, the bundle, or the log. The request body is not logged either.

A machine that has not been replaced still receives the key the way it always has, until its castlet sends that header. A replaced machine receives the key again until the new castlet sends the header. Nothing forces a replacement. Replace the control plane before the image: a new image talking to an older control plane would send model calls to a route that older build does not have.

The hash of secret names and values still includes the key, so rotating it reloads the guest the way other secret changes do. The hash is not a secret. The values are still not logged. The guest reads the current key through the forwarder on each call.

If a run needs a key and the variable is empty, the run fails at once with: No key for provider DigitalOcean. Ask the owner to add it. A keyless provider, such as ollama, does not need a variable.

Settings lists every keyed provider. The newest vault row for that provider wins over the process environment. If the vault has no row, the process environment is still used, so an existing agent keeps working. See `docs/secrets.md`.

`CASTBOT_DEV_ECHO=1` turns on the local echo runtime. It is off by default. Startup refuses the flag when `CASTBOT_PUBLIC_URL` is https and the host is not localhost, 127.0.0.1, or ::1.

## Supported providers

CastBot supports seven keyed cloud providers plus local keyless Ollama:

| Provider | Model prefix examples | Env fallback variable |
| --- | --- | --- |
| OpenRouter | `openrouter/...` | `CASTBOT_PROVIDER_KEY_OPENROUTER` |
| DigitalOcean | `digitalocean/...` | `CASTBOT_PROVIDER_KEY_DIGITALOCEAN` |
| OpenAI | `openai-api/...` | `CASTBOT_PROVIDER_KEY_OPENAI_API` |
| Anthropic | `anthropic/...` | `CASTBOT_PROVIDER_KEY_ANTHROPIC` |
| Google Gemini | `gemini/...` | `CASTBOT_PROVIDER_KEY_GEMINI` |
| xAI | `xai/...` | `CASTBOT_PROVIDER_KEY_XAI` |
| OpenCode Go | `opencode-go/...` | `CASTBOT_PROVIDER_KEY_OPENCODE_GO` |
| Local Ollama | `ollama/<model>` | Keyless; set `OLLAMA_BASE_URL` (for example `http://127.0.0.1:11434`) |

## Model usage metering

When model requests travel through CastBot's host model proxy, CastBot records per-call token buckets (non-cached input, cache read, cache write, and output tokens) and computes estimated USD cost using built-in model rates (local Ollama models estimate at `$0.00`).

Open **Settings -> Usage** (`/settings#usage`) to view monthly tokens, today's estimated spend, this month's estimated spend, and a per-agent breakdown. Each agent's panel also shows its own token and spend summary.

## Model fallback chains

To keep agents responsive during upstream outages or rate limits, you can configure ordered fallback models at two levels:

- **Per-agent fallbacks**: Set up to 5 fallback models in the agent create or edit form (`/new-agent`, `/agents/{id}/edit`).
- **Account default fallbacks**: Set an account-wide fallback chain under **Settings -> Usage** (`/settings#usage`, `POST /settings/model-fallbacks`).

When a proxied model request arrives, CastBot attempts `[primary, agent fallbacks..., account default fallbacks...]` in order before streaming any bytes to the machine:

- **Failover triggers**: Transport, dial, and per-candidate response-header timeouts (15 seconds by default), plus retryable upstream HTTP errors (`408`, `429`, `500`, `502`, `503`, `504`, `529`). Non-retryable client errors such as `400` or `404` are returned directly without retrying.
- **Same-protocol and cross-protocol**: Zero-translation failover across all OpenAI-compatible providers and Anthropic-to-Anthropic, plus automatic request and response translation (non-streaming JSON and streaming SSE, including tool calls) between `anthropic-api/*` (`/messages`) and OpenAI-compatible (`/chat/completions`) providers. Parameters such as `temperature` are automatically stripped when a fallback matches `omitTemperatureModels` in the manifest.
- **Metering, caps, and auditing**: Hard spend caps are enforced fail-closed before dialing any candidate. Token usage and estimated cost are recorded against the actual served `(provider, model)` so cost reflects the fallback model's pricing. Every failover records a `model.fallback` audit event without logging provider keys or message bodies.

## Spend budget caps

To prevent runaway model bills, you can configure hard USD spend caps under **Settings -> Usage**:

- **Account-wide caps**: Daily and/or monthly USD caps covering all agents on your account (`POST /settings/budget`).
- **Per-agent caps**: Daily and/or monthly USD caps scoped to a single agent (`POST /settings/budget/agent`).
- **Fail-closed enforcement**: Before forwarding each proxied model call, the control plane checks all applicable caps in your account's timezone. Once a daily or monthly cap is reached (or if the budget store cannot be read), new model calls are blocked until the window resets or you raise/clear the cap, and a `model.budget_exceeded` audit event is recorded.

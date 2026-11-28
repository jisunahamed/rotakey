# OpenRouter through Rotakey

Implementation reference, checked against OpenRouter documentation on 2026-11-28.

## Setup and credentials

Add a provider with base URL `https://openrouter.ai/api/v1`, its OpenRouter API key, and normal Bearer authentication. Rotakey recognizes this host and uses its native adapter even if the provider's compatibility selector is Anthropic or its text-endpoint preference is Responses. The coding proxy is bypassed for this provider; it is not a multimodal OpenRouter transport.

Use **Load models** and select the public aliases you want to expose. Discovery requests `output_modalities=all` and enriches the result with the image and speech catalogs, including voices and parameter schemas. It does not bill an arbitrary model just to validate a key. Catalog declarations are not a live inference test. Non-text model checks validate catalog availability rather than silently generating a paid video/image/audio sample.

Discovery does not automatically expose every model to users. Enabled aliases remain the operator's choice. A background refresh every 15 minutes updates existing routes and retains the last successful catalog on failure. Metadata older than 30 minutes is marked stale. Endpoint-specific metadata refreshes on capability inspection and is cached for an hour. Model deletion from a catalog does not delete operator routes.

The MCP login is a documentation/development connection. It is not installed as the production upstream credential. The production provider still needs its own API key.

Your website keeps the **Rotakey gateway key on its backend**. Users authenticate to your website; do not put the shared gateway key in browser JavaScript. Shared-key caller IDs are affinity hints, not separate authorization identities. Your backend must enforce ownership of request IDs, files, jobs and usage records.

## Discover models and capabilities

```bash
curl "$ROTAKEY_BASE/v1/models" -H "Authorization: Bearer $ROTAKEY_KEY"
curl "$ROTAKEY_BASE/v1/models/your-public-alias/capabilities" \
  -H "Authorization: Bearer $ROTAKEY_KEY"
curl "$ROTAKEY_BASE/v1/openrouter/manifest" \
  -H "Authorization: Bearer $ROTAKEY_KEY"
```

Model IDs can contain slashes. Append `/capabilities` to the complete alias. Use the catalog's `capabilities_url` when available.

The capabilities envelope retains its existing conservative `features`, `limits`, `endpoints` and `routes` fields. `available_features` exposes capabilities available on at least one route; inspect that route before depending on a feature. Each OpenRouter route adds an `openrouter` object with the typed native model metadata, pricing, supported parameters, specialized catalogs, provider endpoints, source and refresh timestamps. `null`/`unknown` means unverified, not zero or unsupported.

Reasoning effort options use OpenRouter's parameter enum when the catalog declares reasoning support. They are conditional on the actual model/provider endpoint; they are not a claim that every backend implements every effort level identically. Inspect endpoint metadata for narrower constraints.

The authenticated manifest is the machine-readable endpoint coverage list. `internal/app/openrouter_manifest.json` is its source. Resource operations marked upstream-dependent forward actual upstream errors rather than reporting fake support. Account payments, credits, BYOK credential management, workspaces and API-key management are deliberately not proxied.

## Three conversation protocols

All three public conversation endpoints use the matching native OpenRouter endpoint:

| Rotakey path | Upstream wire format |
| --- | --- |
| `/v1/chat/completions` | OpenAI Chat Completions |
| `/v1/responses` | OpenAI Responses |
| `/v1/messages` | Anthropic Messages |

This applies to conversation-capable models, including models from authors other than OpenAI/Anthropic. Dedicated transcription, speech, embeddings, rerank, image and video models use their own endpoints; an API protocol cannot turn an embedding vector into an Anthropic assistant message.

Rotakey resolves the public alias to the upstream model and preserves native fields, including future extension fields. Generic compatibility stripping, output-budget inflation and repair-agent payload edits are bypassed for this adapter. Native successful response bodies are forwarded unchanged, including the upstream model ID. The gateway request ID associates them with the public alias in the usage record.

Use native schemas for `reasoning`, `reasoning_effort`, `reasoning_details`, `thinking`, `output_config`, tools, tool choice, parallel calls, response format/JSON schema, log probabilities, sampling, provider routing, privacy options, presets, plugins/server tools, PDFs and multimodal content blocks. Provider-specific restrictions still apply. Do not copy Anthropic content blocks into Responses `input`: use the documented wire schema for that endpoint.

```python
import os
from openai import OpenAI

client = OpenAI(
    api_key=os.environ["ROTAKEY_KEY"],
    base_url=os.environ["ROTAKEY_BASE"] + "/v1",
)
reply = client.chat.completions.create(
    model="your-public-alias",
    messages=[{"role": "user", "content": "Explain this clearly."}],
    extra_body={"reasoning": {"effort": "high"}},
    extra_headers={
        "X-Rotakey-User-Id": "opaque-user-123",
        "X-Rotakey-Session-Id": "conversation-456",
    },
)
print(reply)
```

```javascript
const response = await fetch(`${process.env.ROTAKEY_BASE}/v1/messages`, {
  method: "POST",
  headers: {
    Authorization: `Bearer ${process.env.ROTAKEY_KEY}`,
    "Content-Type": "application/json",
    "Anthropic-Version": "2023-06-01",
    "X-Rotakey-User-Id": "opaque-user-123",
    "X-Rotakey-Session-Id": "conversation-456"
  },
  body: JSON.stringify({
    model: "your-public-alias",
    max_tokens: 1024,
    messages: [{ role: "user", content: "Hello" }]
  })
});
if (!response.ok) throw new Error(await response.text());
console.log(await response.json());
```

These are backend examples. OpenAI SDK `responses.create` uses the same base URL. Anthropic SDK clients use the Rotakey origin with their normal Messages request shape and supported authentication headers.

## Prompt caching and identity

Prompt caching reuses input computation while the model generates a new answer. It does **not** mean returning the previous complete answer.

Identifier precedence is preserved:

1. Native body `session_id`.
2. Native `x-session-id` header.
3. Native `prompt_cache_key`.
4. If none is supplied, Rotakey can derive a stable opaque session from `X-Rotakey-User-Id`, `X-Rotakey-Session-Id` and the upstream model, using an HMAC with the application master key.

Send a stable, opaque user ID and a separate conversation/session ID from your website backend. Keep them unchanged across turns. No email/phone is required. A user ID alone is not enough to identify distinct conversations, so the gateway does not synthesize a conversation from it alone. If identifiers are absent, Rotakey/OpenRouter can use best-effort conversation-prefix affinity; neither IP nor User-Agent is treated as a verified user identity.

Rotakey prefers the same healthy upstream credential for a session where possible, while preserving queue/quota rules and availability. OpenRouter's own provider stickiness remains best-effort and can be overridden by explicit routing preferences. A key rotation, changed model, changed prefix, TTL expiry or provider change can cause a miss.

Keep stable system instructions and tool definitions at the start. Put changing timestamps and request-specific material later. Never put API keys into the prompt. Stable session identifiers alone do not guarantee a cache hit.

Client-provided cache controls are retained, including nested breakpoints and TTL. Automatic provider caching remains enabled naturally. For Anthropic models, Rotakey can add the documented five-minute automatic cache boundary only after observing a sufficiently large reused prefix and published cache read/write rates that break even within two reads. If pricing or reuse is unknown, it leaves native behavior untouched. It never sends paid warm-up requests. `X-Rotakey-Prompt-Cache: off` disables gateway-added prompt controls; it does not disable provider-internal automatic caching.

For Responses, use its supported `prompt_cache_breakpoint` form for per-block caching; do not assume Anthropic per-block `cache_control` inside Responses input is accepted. Top-level automatic `cache_control` is a distinct option.

Cache writes may have a surcharge. Neither a discount nor a cache hit is guaranteed. Check reported cached tokens and actual cost before judging savings.

## Complete-response caching: opt-in

```http
X-OpenRouter-Cache: true
X-OpenRouter-Cache-TTL: 300
```

This can return the previous entire answer. It is off by default in Rotakey; upstream presets may also configure it. Use `X-OpenRouter-Cache: false` to opt out, and the documented `X-OpenRouter-Cache-Clear: true` with caching enabled to request a refresh.

The documented supported endpoints are Chat Completions, Responses, Messages and embeddings. Do not assume dedicated speech, image or video generations support this cache. Rotakey forwards cache status/age/TTL/source-ID and generation-ID headers.

OpenRouter scopes entries to its API key and the relevant endpoint/body/model/streaming identity. Header-only application user IDs do not isolate response-cache entries. For private per-user caching, use a supported native **body** namespace/session field and verify that endpoint's schema. If the endpoint has no suitable namespace, leave response caching off for private requests. Do not insert fake user text solely to influence a cache key.

A response-cache hit may legitimately contain real output with zero billable tokens. Rotakey forwards the content; it does not turn that into an empty reply or issue another paid request. Concurrent identical requests may both miss; Rotakey does not implement local answer caching or request coalescing.

## Audio, images, video and retrieval

| Operation | Request | Response |
| --- | --- | --- |
| STT | `POST /v1/audio/transcriptions`; native JSON `input_audio` or multipart file | Native transcription JSON/events where supported |
| TTS | `POST /v1/audio/speech`; model, input/turns, supported voice/options | Raw audio, or native URL JSON with `output_delivery: "url"` |
| Conversational audio | Native audio parts on a conversation-capable model | Native text/audio response |
| Images | `POST /v1/images`; model and native image parameters | Native image result |
| Videos | `POST /v1/videos`; model and native video parameters | Accepted job; poll and retrieve content |
| Embeddings | `POST /v1/embeddings` | Native vectors/usage |
| Rerank | `POST /v1/rerank`; query, documents, optional top_n | Native scores/indices/usage |

```bash
curl "$ROTAKEY_BASE/v1/audio/transcriptions" \
  -H "Authorization: Bearer $ROTAKEY_KEY" \
  -F model=your-stt-alias -F file=@speech.wav

curl "$ROTAKEY_BASE/v1/audio/speech" \
  -H "Authorization: Bearer $ROTAKEY_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"your-tts-alias","input":"Hello","voice":"a-voice-from-the-catalog"}' \
  --output speech.mp3
```

Choose voices, formats, sample rates, instructions, speed, resolutions, aspect ratios, durations, reference images/audio and provider options from the relevant model and endpoint catalog. They vary by model. Rotakey preserves native fields instead of limiting all models to a hardcoded common subset.

Binary responses must be read as bytes/streams. Do not call `.json()` on an audio response. With URL delivery, handle URL expiry and download promptly if long-term retention is required. The gateway does not mirror the entire generated media into its usage ledger.

Image generation uses `/v1/images`, not an assumed `/v1/images/generations` alias. Audio translation remains available for existing providers where supported; it is not advertised as an OpenRouter endpoint.

## Jobs, files, containers and batches

Video and batch IDs are bound to the original provider and credential in PostgreSQL. Polling/result retrieval uses that same credential after restart. Rotakey's background worker polls accepted video/batch jobs; it never recreates them. The provider concurrency limit covers outbound calls, not the entire lifetime of an asynchronous remote job.

For resource uploads/lists with no model in the body, select the OpenRouter account using:

```http
X-Rotakey-Model: an-enabled-openrouter-alias
```

Use `/v1/files` for upload/list/retrieve/delete/content and `/v1/containers` for supported container operations. Existing native Anthropic file routes remain available when the OpenRouter selector/binding is absent. Resource-backed inference, including `file_id`, `input_file_id`, `container_id` and `previous_response_id`, is pinned to the creating credential; conflicting references fail before a new inference call. Upload/create resources through Rotakey so that it knows their ownership.

`POST /v1/batches` uses OpenRouter's native shape: one `model`, one `endpoint` and `requests` with `custom_id` and `body`, or its supported `input` alternative. Item model aliases are translated consistently; a batch cannot secretly mix models. Follow upstream batch restrictions, including modality and data-retention limitations. Deleting a batch is not cancellation; no unsupported cancel operation is fabricated.

For `callback_url`, OpenRouter calls your application directly. Your application must verify the official webhook signature, protect against replay and retain fallback polling. Rotakey does not accept unverified webhook callbacks to change its accounting.

Resource operations vary by endpoint and provider. A public proxy route's existence is not a promise that the upstream implements that method. Actual upstream status and errors are retained. An unavailable/disabled original credential results in an explicit error; resources are not tried with unrelated keys.

## Streaming, errors, retry and queue

SSE data, comments/keepalives, reasoning, signatures, tool argument fragments, audio payloads and terminal events are forwarded unchanged. An independent bounded observer extracts accounting metadata; it never rewrites the wire stream. Account for multiline SSE data and `[DONE]` in client parsers.

HTTP success does not require positive output tokens or text. A successful image/tool/reasoning-only response is not empty. If the upstream itself emits an error envelope/event, it is forwarded and identified in logs rather than replaced with a fabricated success.

There is no replay after response delivery starts. A connection failure before headers is marked `submission_unknown`: the upstream may already have accepted a paid call, so Rotakey does not blindly repeat it. Explicit retryable upstream errors can use configured fallback before delivery; async submissions are not blindly retried on 5xx. Upstream 429 respects cooldown/Retry-After and queued admission.

All inference endpoints share provider FIFO admission and key quotas. Queue wait does not consume running slots/quota or provider execution timeouts. Slots are held until response body completion/close. Client cancellation stops the connected request; it cannot guarantee a remote async job was cancelled.

## Usage and cost

Capture the `X-Request-ID` response header, then read:

```bash
curl "$ROTAKEY_BASE/v1/requests/$REQUEST_ID/usage" \
  -H "Authorization: Bearer $ROTAKEY_KEY"
```

OpenRouter records include raw native `usage`, `normalized_usage`, `generation_id`, exact decimal-string `cost_usd`, currency, settlement, delivery status and cache headers. Normalized counters include cached-input/cache-write/reasoning/audio units when reported, with missing values left null. Counter definitions vary: do not add cached tokens to a total that already includes them. Raw native usage is authoritative when a provider uses another unit.

`reported` means the response reported a cost; `settled` means a later generation lookup supplied it; `pending` means not yet known; `unavailable` means settlement could not obtain it within the retry window. `delivered` describes client delivery, not whether the provider incurred a charge. Unknown cost is null, not zero. A measured zero is retained as zero.

Settlement uses the creating key and metadata lookup only, never a new inference. Row locks and a charged watermark prevent double-charging tracked balances. The compact ledger survives request-body backup/cleanup. Admin request details show the reported cost and cache counters; model details expose the typed catalog and endpoint options.

## Live/realtime limitation

Text SSE, streaming TTS and bidirectional live voice are different features. No OpenRouter WebSocket/WebRTC live inference transport was verified in the current reference. Capabilities therefore report realtime unavailable. Rotakey does not secretly route to a direct provider. Add an adapter only after an official transport is documented and tested.

## Validation and deployment

Tests cover protocol preservation, alias mapping, zero-token content, binary/SSE integrity, multiline fragmented usage, cache identity/economics, all catalog modalities, multipart audio, resource affinity, durable accounting and idempotent charging. Existing provider-queue tests cover multiple keys/models/workers and cancellation. Integration services must be disposable; never point `TEST_DATABASE_URL`/`TEST_REDIS_URL` at production.

No paid live inference is run automatically during discovery or deployment. Use the explicit canary script with chosen models and a spending ceiling. If no production OpenRouter provider/key is configured, live paid acceptance remains pending even when adapter/fixture tests pass.

Deployment uses an additive migration, a database backup and previous image retention. Build and test first, then gracefully replace the app. Existing non-OpenRouter providers retain their adapters. Rollback can restore the prior image; do not delete the additive ledger tables as part of rollback.

## Official references

- [Model catalog](https://openrouter.ai/docs/api_reference/models)
- [Parameters](https://openrouter.ai/docs/api_reference/parameters)
- [Prompt caching](https://openrouter.ai/docs/guides/best-practices/prompt-caching)
- [Response caching](https://openrouter.ai/docs/guides/features/response-caching)
- [Audio](https://openrouter.ai/docs/guides/overview/multimodal/audio)
- [Image generation](https://openrouter.ai/docs/guides/overview/multimodal/image-generation)
- [Video generation](https://openrouter.ai/docs/api_reference/videos)
- [Batch quickstart](https://openrouter.ai/docs/batch-quickstart)

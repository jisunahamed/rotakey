# Torve AI integration with Rotakey Business API

Use the base URL shown in **Business → Torve AI**. Rotakey uses a separate OpenRouter inference key for each Torve user. Torve decides eligibility and provides the spending limit. Requests use the same OpenRouter model IDs and native request and response formats.

## Set up the business

1. Create a dedicated OpenRouter workspace and issue a workspace-scoped, read/write Management Key.
2. In Rotakey **Business**, enter the business name, workspace UUID and Management Key. Choose the maximum number of running inference requests for the business. The default is 32.
3. Select **Verify connection**. This checks workspace metadata. The first key creation confirms write permission. Neither step runs a model.
4. Select **Create business token**. Store the displayed token in the Torve backend's secret store and set the base URL. Token rotation replaces the current token immediately.

| Torve backend setting | Value |
| --- | --- |
| `ROTAKEY_BUSINESS_URL` | `https://rotakey.example/business/biz_…` with no trailing slash |
| `ROTAKEY_BUSINESS_TOKEN` | Token issued by the Rotakey Business page |
| User record | Stable Torve ID, Rotakey `user_id`, upstream key `data.hash`, and encrypted OpenRouter inference key |

Torve authenticates its own users and derives the external ID from its trusted account record. Use an opaque ID up to 180 characters. UUIDs and IDs such as `torve:user-123` work. Keep both the business token and the issued inference keys on the server. Keep the original provisioning operation ID until the operation is resolved.

## Provision a user

The backend checks eligibility and selects a finite, positive USD spending limit for each user. It then sends:

```bash
curl "$ROTAKEY_BUSINESS_URL/v1/keys" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN" \
  -H "Idempotency-Key: provision-8d942f8d" \
  -H "Content-Type: application/json" \
  -d '{"external_user_id":"torve:user-123","limit":10,"limit_reset":"monthly"}'
```

A successful `201` contains OpenRouter's `data` and plaintext inference `key` plus `external_user_id` and `user_id`. Store the secret atomically with the local mapping. The OpenRouter Management Key never appears in the response. Optional inputs include `name`, future RFC3339 `expires_at`, and `include_byok_in_limit`. Limits reset at the upstream schedule. OpenRouter uses UTC for the reset.

On `202`, read `Retry-After` and retry the same request with the same idempotency key and body. On a network error without a response, retry the same operation. The original key is replayable to the authenticated backend for up to 24 hours after successful provisioning. A changed payload with the same idempotency key returns `409`. A separate create for a user with an existing key also returns `409` with the existing mapping. Use explicit rotation if the successful key delivery cannot be recovered after the replay window.

For an uncertain upstream create, Rotakey searches the workspace by its operation-specific name and revokes a matching orphan before allowing a new create. Once the operation returns `operation_closed`, check the user record before starting a new operation. Rotation first revokes the previous key, then provisions the replacement. A failed rotation can temporarily leave a user without an active key. Revocation uses the key hash and can report `revocation_pending` until acknowledged by the provider.

## Send model requests

The Torve backend adds the business token and Torve ID from its session on every request. Rotakey finds that user's current OpenRouter key, calls OpenRouter with it, and returns the native payload. Torve can keep its SDK and use the appropriate base URL.

```typescript
import OpenAI from "openai";

const root = process.env.ROTAKEY_BUSINESS_URL!;
const token = process.env.ROTAKEY_BUSINESS_TOKEN!;

function openRouterForUser(externalUserId: string) {
  return new OpenAI({
    baseURL: root + "/v1",
    apiKey: token,
    maxRetries: 0,
    defaultHeaders: { "X-Rotakey-User-Id": externalUserId },
  });
}

// externalUserId comes from Torve's backend session mapping.
const response = await openRouterForUser(externalUserId).responses.create({
  model: modelId,
  input: "Hello",
}).withResponse();

const requestId = response.response.headers.get("x-request-id");
```

For Anthropic SDKs, supply the business root without `/v1` when the client appends that path. Set the SDK API key to the business token and set `X-Rotakey-User-Id` on the request. Anthropic headers such as `anthropic-version` and `anthropic-beta` are forwarded. Chat Completions and Responses use the standard OpenAI paths. Streaming tools, reasoning, cache controls and binary media use their documented provider formats. The Business API token authorizes the Torve backend across its users, so enforce user ownership there before dispatch.

| Purpose | Business path |
| --- | --- |
| User-filtered catalog with all output modalities | `GET /v1/models` or `GET /v1/models/user` |
| Model capabilities and upstream metadata | `GET /v1/models/{author}/{slug}/capabilities` |
| Chat, Responses and Anthropic Messages | `POST /v1/chat/completions`, `POST /v1/responses`, `POST /v1/messages` |
| Speech-to-text, TTS | `POST /v1/audio/transcriptions`, `POST /v1/audio/speech` |
| Image, video, embeddings and rerank | `POST /v1/images`, `POST /v1/videos`, `POST /v1/embeddings`, `POST /v1/rerank` |
| Inference resources | Documented file, container, batch, video and response lifecycle routes |

The model's capabilities and OpenRouter workspace policies determine what it can do. For example, a transcription model uses its audio route. For image and TTS model options, use the dedicated upstream catalogs at `/v1/images/models` and `/v1/audio/speech/models`. Resource IDs must be created through this Business API for this user and key version. Files, batches and containers are listed from the Business API's ownership records. Existing resources remain bound to the creating key when a key is rotated. Supported resource methods can still return an upstream unsupported status.

### Usage for a response or stream

Read the native usage from the response when available. Capture `X-Request-ID` before reading an SSE or binary stream. Then make a separate authenticated request:

```bash
curl "$ROTAKEY_BUSINESS_URL/v1/requests/$REQUEST_ID/usage" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN" \
  -H "X-Rotakey-User-Id: torve:user-123"
```

This endpoint returns native `usage`, `normalized_usage`, generation ID, `cost_usd` as a decimal string or null, and delivery status. A `202` is pending. Poll using `Retry-After`, even after the stream closes. Terminal settlement is `reported`, `settled` or `unavailable`. A cost of `"0"` is a reported zero. Null means unknown. OpenRouter-reported cached tokens may already be included in input totals. Fields absent upstream stay unknown.

Rotakey forwards the upstream error status and stream content. A connection failure before response headers can still represent a dispatched request. Disable automatic retries on paid inference, especially for streaming and async submissions. Inspect usage and resource state before repeating a request. Retrying an idempotent **key creation** follows the separate provisioning rules above.

Calls made with the issued key directly at OpenRouter bypass Rotakey's per-request ledger. `GET /v1/usage` reports Rotakey-observed usage. `GET /v1/keys/{hash}` returns upstream key-wide usage, which can include those direct calls. Use the appropriate total for reconciliation and avoid summing overlapping totals.

## Management interface

These paths are relative to the business root and use the business token. List operations support pagination as noted below.

| Method and path | Access and behavior |
| --- | --- |
| `POST /v1/keys` | Provision for an eligible user. Positive limit and idempotency key required. |
| `GET /v1/keys?limit=100&offset=0` | Paginated managed key list with upstream usage metadata when available. |
| `GET /v1/keys/{hash}` | OpenRouter metadata for a managed key. |
| `PATCH /v1/keys/{hash}` | Update name, positive limit, reset schedule, BYOK inclusion or disabled status. |
| `DELETE /v1/keys/{hash}` | Revoke a managed key. May return pending. |
| `GET /v1/users?limit=100&offset=0` | User list and active and total counts. |
| `GET /v1/users/{external_user_id}` | Rotakey ID and current or most recent key metadata. |
| `POST /v1/users/{external_user_id}/rotate-key` | Revoke and replace the key for the same user. Supply the new limit and a new idempotency key. |
| `GET /v1/usage` | Aggregate by optional query fields `external_user_id`, `model`, `from` and `to`. The default range is 30 days. UTC RFC3339 filters accept up to 366 days. |
| `GET /v1/requests/{request_id}/usage` | Reported usage for one business request. Supply the user ID to enforce a user match. |
| `GET /v1/management/manifest` | Current workspace operation allowlist and workspace write setting. |
| Workspace, activity, guardrail and preset reads | Fixed to the configured workspace and subject to upstream permission and resource verification. |
| Guardrail and preset writes in the manifest | Disabled by default. Business admin must enable workspace writes. |

OpenRouter account billing, organization management and management-key administration are outside this API. Upstream workspace-scoped operations are intentionally listed by method and path in the manifest. The gateway has no arbitrary management proxy.

## Operator checks

Run local tests against disposable PostgreSQL and Redis using `TEST_DATABASE_URL` and `TEST_REDIS_URL`. The fixture substitutes an OpenRouter transport and makes no paid calls. Before live enablement, verify the real workspace Management Key, create one test user with a small positive spend limit, test a catalog and an approved low-cost request through the three conversation paths, check usage, and revoke the test key. Save the production token in Torve's secret store only after those checks.

- [OpenRouter scoped Management Keys](https://openrouter.ai/blog/announcements/scoped-management-keys/)
- [OpenRouter key creation](https://openrouter.ai/docs/api/api-reference/api-keys/create-keys)
- [OpenRouter generation metadata](https://openrouter.ai/docs/api/api-reference/generations/get-generation)

## Model cards before user provisioning

Torve can build its model picker before there are any Torve users or OpenRouter
inference keys. Its backend uses the Business API token:

```bash
curl "$ROTAKEY_BUSINESS_URL/v1/catalog/models" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN"
```

Render one card per `data[].id`. Each card includes `name`, `description`,
`context_length`, `max_output_tokens`, input/output modalities, `tool_calling`,
`vision_input`, OpenRouter's `pricing`, `supported_parameters`, and `endpoints`
when provided. Null means the source did not provide the field. Vision refers to
image input. Tools and pricing describe the catalog and can vary by endpoint.
For text prices, OpenRouter's prompt and completion rates are USD per token.
Multiply those fields by 1,000,000 to display USD per million tokens. Preserve
decimal precision and show media prices using their own upstream units.
Do not convert every pricing field to a token rate.

This snapshot is the public OpenRouter discovery catalog. The user's available
models may differ due to workspace policies or provider availability. After
provisioning a user, continue using `GET /v1/models` with
`X-Rotakey-User-Id` to validate access for that user.

Each card also includes `modality_pairs` for discovery and `upstream_metadata`
for the full public OpenRouter catalog record. Consult the endpoint's available
capabilities before using a particular input/output combination.

Rotakey checks the catalog about every six hours. Poll
`GET /v1/catalog/status` with the same business token. When `revision` changes,
download `/v1/catalog/models` and replace the old catalog atomically. Compare
`checked_at` (last successful check) with `changed_at` (last content change).
`changes` lists added, updated and removed IDs relative to
`previous_revision`. If Torve missed multiple revisions, use the full
snapshot. A failed refresh retains the last good catalog with status fields
`last_refresh_failed`, `stale` and `attempted_at`. The Business Connection
page displays the counts and update state. Keep the Business API token on the
backend and publish only the card data through Torve's own site.

Business inference appears in the main Rotakey **Requests** view under
`Business · <name>`. Enabling the global request body capture setting also
saves encrypted Business model request and response bodies, including streamed
responses. Key provisioning and Business management calls are outside this capture.

See the [Torve model catalog API guide](TORVE-MODEL-CATALOG.md) for the standalone
endpoint reference and a backend sync example.

For cache controls, cached token usage and Deal billing, see [Prompt cache usage for Torve](TORVE-PROMPT-CACHE.md).

# Torve model catalog API

Torve can show model cards before a customer signs up or gets an OpenRouter key. Call the catalog from the Torve backend with the Business API token and publish the returned card data through Torve's own site.

See [Torve integration for detailed model catalogs](TORVE-CATALOG-DETAILS.md) for provider endpoint details, public model IDs, durable snapshots, and delivery history.

## Connection

In Rotakey → Business → Torve AI → Connection, copy the **Catalog URL**. It looks like:

```text
https://api.inmetech.cloud/business/{business_id}/v1/catalog/models
```

Store the business root as `ROTAKEY_BUSINESS_URL` and the token as `ROTAKEY_BUSINESS_TOKEN` on the server. The business root ends at `/business/{business_id}`.

```bash
curl --fail-with-body "$ROTAKEY_BUSINESS_URL/v1/catalog/models" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN"
```

Use `GET /v1/catalog/status` with the same token for metadata without the model list. Neither endpoint needs `X-Rotakey-User-Id`. The list covers public OpenRouter discovery across output modalities. After provisioning, use the existing `GET /v1/models` with the user's external ID to check which models that user can access.

## Build the cards

| Field | How Torve should use it |
| --- | --- |
| `id`, `name`, `description` | Use `id` as the stable card key and send it as `model` during inference. |
| `context_length`, `max_output_tokens` | Display context and output limits separately. A null value means the catalog did not report it. |
| `tool_calling`, `vision_input` | Show capability badges when true. A null value means unknown. Vision means image input. |
| `input_modalities`, `output_modalities` | Group cards into text, image, speech, transcription, video and other types. |
| `modality_pairs` | Use labels such as `text_to_image` and `image_to_text` for discovery. These combine the published input and output lists. Check the endpoint for the combinations it accepts. |
| `pricing` | Use the upstream decimal prices. Text `prompt` and `completion` are USD per token. Multiply by 1,000,000 using decimal arithmetic for USD per million tokens. Render media rates in their own units. |
| `supported_parameters`, `endpoints` | Show the available settings and API paths when reported. |
| `model_type`, `inference_endpoints` | Use the type as a card label and the Rotakey paths to choose forms and send requests. A null endpoint list means there was no usable upstream list. |
| `supported_voices`, `per_request_limits` | Show voice choices and request limits when reported. |
| `upstream_metadata` | The full public OpenRouter model record. Read extra fields such as architecture and default parameters here. Parameter counts can be shown when OpenRouter publishes them. |

Published catalog prices and model-wide features are discovery information. The endpoint OpenRouter selects can affect capabilities and the final charge. For actual costs use the Business request usage API. [OpenRouter Models API](https://openrouter.ai/docs/api_reference/models)

## Call the endpoint the card advertises

Call paths relative to the Business root with the Business token and
`X-Rotakey-User-Id`. Use the path from the selected card's
`inference_endpoints`. Use the upstream request and response schema for that
path, including its content type. The same model can expose multiple endpoints.
Use a chat composer for models advertising a conversation endpoint and
task-specific forms for the other endpoints.

| Task | Rotakey path | Input and result |
| --- | --- | --- |
| Conversation | `/v1/chat/completions`, `/v1/responses`, `/v1/messages` | Messages or input in the selected wire format. Read the endpoint's JSON or SSE result. |
| Decisions | `/alpha/decisions` | Send `state` and named `questions`. Read typed answers and probabilities. |
| Extractions | `/alpha/extractions` | Send `state` and named `fields`. Read extracted values and their evidence. |
| Embeddings | `/v1/embeddings` | Send `input`. Read vectors from `data`. |
| Rerank | `/v1/rerank` | Send `query`, `documents` and optional `top_n`. Read ranked results. |
| Image generation | `/v1/images` | Send a prompt and model-supported image settings or references. |
| Video generation | `/v1/videos` | Submit a job, then poll `GET /v1/videos/{id}`. |
| Text to speech | `/v1/audio/speech` | Send text and a supported voice. Read the audio response. |
| Transcription | `/v1/audio/transcriptions` | Send the model and audio using the supported JSON or multipart form. |
| Batch | `/v1/batches` | Submit an eligible OpenRouter batch and poll `GET /v1/batches/{id}`. |

For example, on the Decider V1.3 card choose `/alpha/decisions` for a
classification form.

```bash
curl --fail-with-body "$ROTAKEY_BUSINESS_URL/alpha/decisions" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN" \
  -H "X-Rotakey-User-Id: $TORVE_EXTERNAL_USER_ID" \
  -H "Content-Type: application/json" \
  --data '{
    "model": "perplexity/pplx-decider-v1.3:free",
    "state": "The invoice has been paid in full.",
    "questions": {
      "paid": {
        "type": "noul",
        "instructions": "Does the text say that the invoice was paid?"
      }
    }
  }'
```

Read `answers.paid` from the native response. An application that needs to
generate an invoice title can select a conversation model for that task.
[Decider model API](https://openrouter.ai/perplexity/pplx-decider-v1.3%3Afree/)
· [OpenRouter native modality overview](https://openrouter.ai/blog/insights/every-modality-one-api/)

## Keep the catalog up to date

Rotakey rechecks OpenRouter about every six hours. Torve can poll the small status endpoint hourly so its scheduler does not have to line up with Rotakey's check.

```typescript
async function fetchCatalog(path: string) {
  const root = process.env.ROTAKEY_BUSINESS_URL!.replace(/\/$/, "");
  const response = await fetch(root + "/v1/catalog/" + path, {
    headers: { Authorization: "Bearer " + process.env.ROTAKEY_BUSINESS_TOKEN },
    signal: AbortSignal.timeout(25_000),
  });
  if (!response.ok) throw new Error("Catalog HTTP " + response.status);
  return response.json();
}

async function syncModelCards(savedRevision: string | undefined) {
  const status = await fetchCatalog("status");
  // Record status.checked_at, status.stale and status.last_refresh_failed separately.
  if (status.revision === savedRevision) return null;
  const snapshot = await fetchCatalog("models");
  // Store snapshot.data and snapshot.revision together in one transaction.
  return snapshot;
}
```

- `checked_at` is the last successful check, even if the catalog stayed the same. `changed_at` is the last content change. Times are UTC RFC3339.
- `next_check_at` is the estimated next check. `refresh_interval_hours` is the normal refresh interval.
- `revision` changes when the returned cards change. `changes.added`, `changes.updated` and `changes.removed` describe the difference from `previous_revision`. Use the full snapshot to replace your cards, particularly if Torve skipped a revision.
- `last_refresh_failed` or `stale` means the last good snapshot is being served. Keep showing existing cards and report freshness separately. A `503` means no usable snapshot could be read. Keep Torve's existing copy and retry later. A `401` means to check the business token and business URL.

The Torve customer never needs the Business API token to browse the model cards. Create the user's inference key only when Torve's eligibility flow calls for it.

For delivery without a shared schedule, Torve can register a signed callback at `PUT /v1/catalog/webhook`. On `catalog.updated`, fetch the latest snapshot. The setup and signature format are in [Rotakey Business](ROTAKEY-BUSINESS.md#catalog-webhook).

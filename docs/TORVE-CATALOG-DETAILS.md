# Torve integration for detailed model catalogs

For schema 5 rates and the six-hour pricing notification, see [Torve integration for model pricing](TORVE-CATALOG-PRICING.md).

Rotakey publishes the public OpenRouter catalog at `GET /v1/catalog/models` under the existing Business base URL. Send the Business bearer token. Torve can fetch the catalog before provisioning a user. The catalog describes public discovery. Use the user's authenticated `GET /v1/models` to check what their key can access.

## Save the full snapshot

1. Read `GET /v1/catalog/status`. If the revision differs from Torve's saved revision, fetch `GET /v1/catalog/models`. The snapshot response is authoritative for its own revision, timestamps, changes, and data.
2. Replace the list and revision together in a database transaction. Keep every card as raw JSON alongside any indexed fields. Deletions and public ID changes are represented in the replacement list. If production uses a different Torve catalog mapper, verify it persists the complete card.
3. On timeout, `503`, or invalid JSON, keep the last good snapshot. For an initial failed refresh or partial detail coverage, show the available data and retry on the next poll.
4. On a signed `catalog.updated` event, fetch the current snapshot. Return a successful response after Torve's snapshot transaction commits. If the sync fails, return a retryable non-2xx response. For **Verify & Save**, the receiver must return `{ "ok": true, "eventId": "<received event_id>" }` after successful sync or after recognizing a previously committed event.

The local Torve implementation already stores the complete card in `rotakeyCatalogModel.rawJson`. Torve can keep its existing webhook route and schema. To expose the additional details in a Torve UI, read the new fields from the stored raw card. Extend Torve's TypeScript types if that UI needs typed access.

Deploy the Torve receiver fix in `backend/apps/api/src/management/rotakey/rotakey.service.ts` before relying on the webhook acknowledgement as evidence of a saved catalog. Older builds could acknowledge the event and mark it processed even when the catalog sync returned an error. The fixed receiver returns HTTP 503 in that case and leaves the event eligible for retry.

## New fields

| Field | Use |
| --- | --- |
| `provider_details` | Full OpenRouter response for this model's provider endpoints. Read `provider_details.data.endpoints` for provider and service tier, quantization, endpoint pricing, context and prompt/completion limits, parameters, tools, caching, supported media features, status, latency, throughput, and uptime when reported. |
| `image_catalog`, `speech_catalog` | Supplemental records published by OpenRouter's dedicated image and speech model lists. These can describe generation options, voices, and streaming or reference-image support. |
| `upstream_metadata` | The original all-modality public model record. This includes upstream links, architecture, defaults, dates, voice metadata, reasoning, and pricing when reported. |
| `id`, `name` | Rotakey's published ID and display name. Use `id` for requests through Rotakey and for model links. |
| `upstream_id`, `upstream_name` | Original OpenRouter identity when Rotakey overrides the corresponding field. Use `upstream_id ?? id` for a stable reference in Torve's own plan configuration, favorites, analytics, and relations across catalog reloads. |
| `provider_details_count`, `details_checked_at`, `details_failures`, `detail_source_failures` | Snapshot-level coverage and freshness. If an upstream detail lookup fails, Rotakey can retain earlier details for that model. Missing fields mean there is no saved value. |

Rotakey refreshes the base list around every six hours, then retrieves details in the background. A base-list update and its subsequent detail update may publish separate revisions. Provider endpoint statistics represent observations at the time of the detail fetch. Prices and capabilities are discovery data and can vary with the provider used for inference.

## Public ID changes

In **Rotakey → Business → Models**, select a card and save its public ID and display name. The change applies to all Business integrations. Torve should reconcile entitlements and other durable references by upstream identity before replacing its catalog. Use the current published ID for inference.

With a provisioned user, the model URL is `{business_base_url}/v1/models/{public_id}`. Use the Business token and `X-Rotakey-User-Id`. Rotakey resolves published IDs for JSON inference and multipart transcription. Inline JSON batch requests can use published IDs. For pre-uploaded batch JSONL files, Torve should write OpenRouter IDs into the file before upload. Native inference responses can still include upstream model IDs. Private BYOK catalogs keep the provider's model identities.

## Check delivery

In **Rotakey → Business → Activity**, find the catalog snapshot served to the partner and the matching webhook attempts by revision. The snapshot link opens the saved model cards for that revision. A webhook success is the receiver's HTTP acknowledgement. To verify Torve persisted it, compare Torve's saved revision and card count with the snapshot served by Rotakey.

See the [existing catalog routes and examples](TORVE-MODEL-CATALOG.md) and the [webhook signing and registration guide](ROTAKEY-BUSINESS.md#catalog-webhook).

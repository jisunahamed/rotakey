# Torve integration for model pricing

Rotakey Business catalog schema **5** publishes model pricing with the billing unit, source and any provider or variant conditions available from OpenRouter. Use the existing Business token and catalog URL. This is an additive change to `GET /v1/catalog/models`.

## Read and save the rates

Store the full card in `rotakeyCatalogModel.rawJson` together with the snapshot revision. The existing Torve mapper already stores the full card. To show the new fields in Torve Admin, expose `rawJson.pricing_details` and `rawJson.specialized_catalogs` from the admin catalog response and render the rate rows. Keep legacy price fields for existing clients.

| Field | Meaning |
| --- | --- |
| `pricing_details.currency` | USD. |
| `pricing_details.source` | `image_endpoints`, `video_catalog`, `rerank_catalog`, `embeddings_catalog`, `decisions_catalog`, `model_catalog` or `provider_endpoints`. The source describes this set of rows. |
| `pricing_details.status` | `published` means at least one rate is positive. `no_positive_rate_published` means this source supplied only zero rates. `unavailable` means no usable rate was published in this snapshot. Use the model's published availability and rate terms when offering a free plan. |
| `pricing_details.rates[]` | `billable` identifies the charge and variant. `cost_usd` is a decimal string per `unit`. `provider` and `terms` are optional. Use decimal arithmetic and preserve every condition before calculating a quote. |
| `specialized_catalogs` | Full matching upstream records for video, image endpoints, transcription, rerank, embeddings and decisions. Existing `image_catalog` and `speech_catalog` fields carry the dedicated lists for image and speech. |
| `pricing`, `provider_details`, `upstream_metadata` | The original model-wide price fields and overrides, general provider endpoint prices, and raw model metadata. |

For Image API models, render the typed provider rate. Seedream 4.5 publishes `output_image` at `0.04` USD per image and `input_image` at `0` USD per image. Resolution tiers and other conditions are retained when the endpoint supplies them. [Image endpoint API](https://openrouter.ai/docs/api/api-reference/images/list-image-model-endpoints)

For Video API models, render the SKU and its variant. Seedance 2.0 publishes a base `video_tokens` rate of `0.000007` USD per video token, plus 1080p, 4K and video-input rates. The cost of a clip depends on the selected SKU and its billable token count. Other video models publish duration-based charges or minimums. Cent-denominated SKUs are represented in USD in `pricing_details`, with the source amounts preserved in `specialized_catalogs.video.pricing_skus`. [Seedance 2.0 billing](https://openrouter.ai/bytedance/seedance-2.0) · [Video discovery](https://openrouter.ai/collections/video-models)

For text, embeddings, rerank and decisions, show the model-wide USD per-token or per-request fields and keep provider-specific pricing and overrides. For example, Rerank 5 Fast posts a per-input-token price, while Rerank 4 Pro posts a per-search price. Speech and transcription can bill by characters, audio duration or tokens. An `unspecified` unit means the machine-readable source provides an amount without a reliable billing unit for that field. Display the amount and field name as published, with the model's OpenRouter page available for unit verification. [Rerank 5 Fast](https://openrouter.ai/cohere/rerank-5-fast) · [Transcription pricing](https://openrouter.ai/collections/speech-to-text-models/)

For completed inference, record the actual charge from Rotakey's Business usage data or the upstream usage record. Catalog rates describe published terms before the request.

## Six-hour delivery

After a complete refresh attempt, Rotakey publishes the saved snapshot and signs a `catalog.updated` event. A new scheduled check sends an event even if the content revision stays the same. The event includes `details_checked_at` and a distinct `event_id` for the check. Deduplicate by `event_id`. Fetch the latest snapshot on the webhook using the existing Business URL and token, and acknowledge only after the save succeeds. Unchanged content can reuse the stored cards and update the freshness state. Inspect `detail_source_failures` for partial upstream failures and retain the last saved pricing for the affected source. Rotakey records the revision fetch and webhook attempts in Business → Activity.

## Routing and public IDs

Torve should send Business inference to `{business_base_url}/v1/...` with its Business token and user ID. Provider gateway calls use the root `/v1/...` with gateway credentials. Each route resolves models from its own catalog, including when both catalogs contain the same public ID or the same OpenRouter upstream model. Business → Models marks IDs that also appear under Providers. Assign a distinct Business public ID if needed. For durable Torve references, use `upstream_id ?? id`, and use the published `id` for Business inference.

See the [catalog integration guide](TORVE-CATALOG-DETAILS.md) for the existing ingest and webhook contract.

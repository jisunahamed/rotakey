# Torve integration with the Rotakey Deal catalog

## Connect

| Setting | Value |
| --- | --- |
| Catalog URL | `https://api.inmetech.cloud/v1/deal/catalog` |
| Method | `GET` |
| Authorization | `Bearer <Deal API key>` |
| Inference base URL | `https://api.inmetech.cloud/v1` |
| Content type returned | `application/json` |

Generate a Deal key in **Rotakey → Deal → Create Deal key**. Store it as the server secret `ROTAKEY_DEAL_KEY` in Torve. The same Deal key works for catalog reads and inference. Keep it in the Torve backend and serve model details to browsers from the Torve backend.

```sh
curl --fail-with-body --silent --show-error \
  'https://api.inmetech.cloud/v1/deal/catalog' \
  -H "Authorization: Bearer $ROTAKEY_DEAL_KEY" \
  -H 'Accept: application/json'
```

## Read the response

One call returns every enabled, verified and priced Deal model. The response has `object: "list"`, `schema_version: 1`, `generated_at` (UTC), `count` and the `data` array. There is one entry per public alias. `count` reflects the returned list. The response uses no pagination.

| Field in each model | How Torve should use it |
| --- | --- |
| `id`, `display_name`, `type` | Use `id` as the stable match key and pass it as `model` for inference. Show `display_name` in the picker. IDs are case sensitive, such as `deal/glm-5.3-flash`. |
| `pricing`, `currency` | Display the live Rotakey customer rate in USD. Token models return `input_per_million_usd`, `output_per_million_usd` and `request_usd`. Per-image models return `unit: "image"` and `unit_usd`. |
| `benchmark_pricing` | Qubax's comparison price, expressed in the same units as the customer rate. This is a benchmark, not a supplier invoice. |
| `customer_discount_pct` | Use this for Torve's discount display. Rotakey calculates it against the benchmark from the published Deal rate. Keys are `input` and `output` for token prices or `unit` for per-image prices. |
| `source_discount_pct` | Qubax's reported discount at the time of collection. It can differ from `customer_discount_pct` if the operator changes the customer rate. |
| `context_window`, `max_output_tokens`, `default_max_output_tokens` | Context size, reported model output limit and Rotakey's default reply budget, all in tokens. |
| `input_modalities`, `output_modalities` | Supported content types reported by the catalog, including text, image, audio or video where available. |
| `features`, `reasoning_effort_levels`, `endpoints` | Rotakey's advertised feature status, supported reasoning effort values and API paths. Feature status is `supported`, `unsupported` or `unknown`. |
| `source_capabilities`, `supported_features` | Qubax's detailed model capability data. Use this for the detailed model view. Check `endpoints` when choosing a Rotakey inference path. |
| `supported_parameters`, `supported_sampling_parameters`, `per_request_limits` | Upstream request options, sampling controls and any model-specific limits supplied by Qubax. |
| `discounted_capacity_usd`, `discounted_offer_count`, `availability_7d_pct` | Qubax's recorded capacity, discount offer count and seven-day availability. Capacity is a credit snapshot. |
| `release_date`, `catalog_observed_at`, `updated_at` | Provider release date, source snapshot time and Rotakey route update time. Use `catalog_observed_at` when showing freshness of supplier data. |

Supplier-derived fields may be absent or `null`. Show them as unavailable. A customer discount below 0 means the customer rate exceeds the benchmark. A zero published rate for one component applies to that component only. Supplier costs and credentials stay in Rotakey's admin system.

### Example model excerpt

The following excerpt illustrates the field layout. Use the live response for current values.

```json
{
  "id": "deal/glm-5.4",
  "display_name": "GLM 5.4",
  "type": "multimodal",
  "currency": "USD",
  "pricing": {
    "input_per_million_usd": 0.063,
    "output_per_million_usd": 0.198,
    "request_usd": 0
  },
  "benchmark_pricing": {
    "input_per_million_usd": 1.2,
    "output_per_million_usd": 4
  },
  "customer_discount_pct": { "input": 94.75, "output": 95.05 },
  "context_window": 1000000,
  "max_output_tokens": 131072,
  "input_modalities": ["text", "image", "video"],
  "output_modalities": ["text"],
  "features": {
    "vision_input": "supported",
    "thinking": "supported",
    "tool_calling": "supported",
    "streaming": "supported"
  },
  "endpoints": ["/v1/chat/completions", "/v1/responses", "/v1/messages"]
}
```

## Store and refresh in Torve

1. Call the catalog from a backend job. Validate the HTTP response, `schema_version`, `count` and unique IDs before saving.
2. Upsert models by `id`. Use the returned customer rates and benchmark fields for display. Keep your last successful snapshot if the response fails validation.
3. After a successful full refresh, mark previously saved IDs absent from the new catalog as unavailable. Preserve model IDs in historical usage.
4. For `401`, check the configured Deal key. For `429`, follow `Retry-After` when present. For `503` or a network failure, retry with backoff.
5. Refreshing Torve copies the latest Rotakey snapshot. A Torve fetch does not run an upstream Qubax import.

## Run inference

Use the same key and the exact `id` selected from the catalog.

```sh
curl --fail-with-body --silent --show-error \
  'https://api.inmetech.cloud/v1/chat/completions' \
  -H "Authorization: Bearer $ROTAKEY_DEAL_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"deal/glm-5.4","messages":[{"role":"user","content":"Hello"}],"stream":false}'
```

## Hourly Deal updates and Torve webhook

Rotakey checks Qubax once per hour. It combines the supplier catalog and the public market feed. For models managed by Qubax, the next successful check updates the model details, supplier rate, benchmark and market data. It updates the customer rate from the catalog by default and preserves a customer rate saved manually by an operator. An operator withdrawal remains in force. A model drops out of the API when the supplier removes it, marks it unavailable, stops publishing a positive discount in both the Models and Market feeds, or has no supported Rotakey endpoint and positive rate. If it qualifies again it can reappear under the same ID. An invalid or suspiciously incomplete feed leaves the last successful catalog in place.

The GET response keeps schema version 1 and adds a numeric `revision`, `checked_at` (UTC time of the last successful supplier check), and optional per-model `market`. Market `price` is the lowest advertised offer. Token models also report `input_per_1m` and `output_per_1m` where present. Media rates carry `unit`. `change_24h_pct` is the market price movement. Market `discount_pct` and `benchmark` describe that offer. Use `pricing` and `customer_discount_pct` for the Torve customer rate and savings. A model with a discount only in the Market feed can qualify for discovery. Its lowest offer does not set the customer rate.

Rotakey sends this notification to the existing Torve Business catalog receiver after every successful supplier check.

```json
{
  "type": "catalog.updated",
  "scope": "deal",
  "event_id": "business-id:deal:17:1760000000000000000",
  "business_id": "business-id",
  "revision": "17",
  "checked_at": "2026-12-12T12:00:00Z",
  "catalog_path": "/v1/deal/catalog"
}
```

1. Validate `X-Rotakey-Timestamp` and `X-Rotakey-Signature` using the existing Business secret and the raw body. The signature is `sha256=` followed by the hex HMAC-SHA256 of `timestamp + "." + raw_body`.
2. For `scope: "deal"`, fetch `GET /v1/deal/catalog` with the Deal key from your backend. Save this catalog separately from Business. Compare the GET revision as a number. A delayed notification can lead to a newer GET revision.
3. Atomically replace the Deal model list after validating the full response. Drop or deactivate absent IDs. Keep the last valid snapshot on error.
4. After saving, return HTTP 200 with `{"ok":true,"eventId":"<event_id>"}`. A repeated event already applied gets the same acknowledgement. Rotakey retries an unacknowledged revision after five minutes. A newer successful refresh supersedes older pending notifications.

The previous GET integration continues to work. If your webhook handler currently only imports Business, add the Deal branch above. Hourly GET polling also works as a fallback.

For per-request cache hits and usage, see [Prompt cache usage for Torve](TORVE-PROMPT-CACHE.md).

# Prompt cache usage for Torve

Use the inference response's `X-Request-ID` to link usage to the correct conversation turn. For streaming requests, read the header before consuming SSE. Track cache usage separately from model catalog prices. Catalogs show published rates, while request usage shows which tokens actually used cache. The catalog webhook still signals catalog updates. Torve fetches usage per request through the endpoints below.

## Deal with Qubax

Send the same system prompt, tools and static context at the beginning of related requests. Place each new user question after that prefix. Use the same model and keep the common prefix identical. Qubax can apply caching automatically for supported OpenAI-compatible models. A published cache rate does not guarantee a hit. [Qubax prompt caching](https://qubax.ai/blog/2026-08-19-how-to-cut-ai-api-costs-prompt-caching-tutorial)

```sh
curl -i -fsS "https://api.inmetech.cloud/v1/requests/$REQUEST_ID/usage" \
  -H "Authorization: Bearer $ROTAKEY_DEAL_KEY"
```

Inspect `prompt_cache` in addition to the existing gateway usage.

```json
{
  "prompt_cache": {
    "source": "qubax_billing",
    "status": "settled",
    "input_tokens": 3000,
    "output_tokens": 12,
    "cached_input_tokens": 2100,
    "cache_write_tokens": 0,
    "hit": true
  }
}
```

The example is illustrative. `hit: false` means a reported zero. Null means unknown. With HTTP 202, poll using `Retry-After`, even if the inference stream has closed. Only persist billing as final when `prompt_cache.status` is `settled`. Stop polling your UI after a bounded period and show that settlement is pending. `unavailable` means settlement could not be verified within the lookup window. Old requests without a recorded Qubax ID and unsupported providers may omit `prompt_cache`. Never infer a cache miss from an omitted field.

Rotakey reads `GET /v1/billing/activity/{X-Qubax-Request-Id}` with the upstream credential recorded for the request. On **Deal → Requests**, operators also see the supplier charge when Qubax reports it. The Deal key exposes token counts and hit status. Keep the customer's price separate from the supplier's charge. [Qubax per-request billing](https://qubax.ai/docs/pricing#cost-of-each-request)

## Business with OpenRouter

Use the existing Business inference paths and user header. On supported routes, user-facing clients should keep reusable content at the beginning of the prompt and the new question at the end. Torve can pass a stable `X-Session-Id` for that user and conversation so OpenRouter can keep provider routing sticky. Generate it on the backend and scope it per user and conversation. Use explicit `cache_control` only for models and protocols that document it, such as a supported Anthropic Messages block. Provider limits, minimum prefix length, and cache lifetimes vary. [OpenRouter prompt caching guide](https://openrouter.ai/docs/guides/best-practices/prompt-caching)

Example inference using an existing public model ID from the Business catalog.

```sh
curl -i -fsS "$ROTAKEY_BUSINESS_URL/v1/chat/completions" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN" \
  -H "X-Rotakey-User-Id: $TORVE_EXTERNAL_USER_ID" \
  -H "X-Session-Id: $TORVE_CONVERSATION_ID" \
  -H 'Content-Type: application/json' \
  -d '{"model":"<public-model-id>","messages":[{"role":"system","content":"<same reusable context>"},{"role":"user","content":"<new question>"}]}'
```

Then fetch the request's reported usage using the same user ID.

```sh
curl -i -fsS "$ROTAKEY_BUSINESS_URL/v1/requests/$REQUEST_ID/usage" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN" \
  -H "X-Rotakey-User-Id: $TORVE_EXTERNAL_USER_ID"
```

- Read `normalized_usage.cached_input_tokens` and `normalized_usage.cache_write_tokens`. Use `cost_usd` and `settlement` for the total charge. A positive cached count is a prompt cache hit. Zero and null have different meanings.
- When reading native usage, Chat Completions can return `usage.prompt_tokens_details.cached_tokens` and `cache_write_tokens`. Anthropic Messages uses `cache_read_input_tokens` and `cache_creation_input_tokens`. Cached tokens may already be included in the reported input total. A cache write can carry its own charge.
- Treat any OpenRouter **response cache** header as a separate signal. It does not measure prompt cache tokens.
- When OpenRouter changes a model's cache prices, the Business catalog webhook tells Torve to fetch the new snapshot. Read `pricing_details.rates[]` for the rate, its unit and terms, and inspect `pricing` and provider details for `input_cache_read`, `input_cache_write`, or `input_cache_write_1h` when present. Check the published revision and refresh timestamps. Preserve unknown rates as unknown. [Business price catalog](TORVE-CATALOG-PRICING.md) · [OpenRouter usage accounting](https://openrouter.ai/docs/cookbook/administration/usage-accounting)

Both routes use a pull API for request usage. Torve can save the settled result by `X-Request-ID` after inference, and expose the hit and token counts to the user who owns the conversation. Keep Business and Deal keys on the Torve server.

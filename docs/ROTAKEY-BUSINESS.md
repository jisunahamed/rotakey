# Rotakey Business কীভাবে কাজ করে

Rotakey Business দিয়ে Torve AI-এর মতো একটি partner নিজের OpenRouter workspace সংযুক্ত করতে পারে। Torve-এর backend Rotakey থেকে model catalog পায়, eligible customer-এর জন্য আলাদা OpenRouter key তৈরি করে এবং সেই customer-এর অনুরোধ ও খরচ তার নিজের key-তে ধরে। নিচের উদাহরণে Torve partner হিসেবে ব্যবহৃত হয়েছে।

```text
Model cards:  Torve backend → Rotakey catalog → OpenRouter public catalog
User key:     Torve backend → Rotakey provisioning → OpenRouter Management API
Inference:    Torve backend → Rotakey → ওই user-এর OpenRouter key → model
Usage:        Torve backend → Rotakey usage API → ওই request-এর হিসাব
```

## ১. Admin setup

1. OpenRouter-এ business-এর জন্য আলাদা workspace রাখুন। সেই workspace-এর জন্য পড়তে ও key তৈরি করতে পারে এমন **Management Key** তৈরি করুন।
2. [Rotakey → Business](https://api.inmetech.cloud/admin/business) থেকে business name, workspace UUID এবং Management Key যোগ করুন।
3. **Connection → Verify connection** চালান। এটি metadata পড়ে। প্রথম সফল provisioning-এ key তৈরির অনুমতি নিশ্চিত হয়।
4. **Create business token** চাপুন। **Business base URL** ও token Torve backend-এর secret/config store-এ সেট করুন। Base URL-এর শেষ অংশ হবে `/business/{business_id}`। নিচের examples ধরে নিচ্ছে URL-এর শেষে slash নেই।

| Credential | কোথায় থাকে | কাজ |
| --- | --- | --- |
| OpenRouter Management Key | Rotakey-তে encrypted | Business workspace-এ inference key তৈরি ও পরিচালনা |
| Rotakey Business API token | Torve backend-এ। Rotakey hash রাখে | Catalog পড়া, key তৈরি, user-এর হয়ে inference ও usage lookup |
| User OpenRouter inference key | Rotakey ও Torve backend-এ encrypted | সংশ্লিষ্ট user-এর model calls এবং upstream billing |

Torve browser বা mobile app-এ এই credentials পাঠানোর দরকার নেই। Torve backend নিজের login session থেকে user ID ও eligibility নির্ধারণ করবে। Business token দিয়ে ওই business-এর একাধিক user-এর হয়ে কাজ করা যায়, তাই Torve backend-এ ownership যাচাই করতে হবে।

## ২. User key ছাড়াই model cards দেখান

```bash
curl --fail-with-body "$ROTAKEY_BUSINESS_URL/v1/catalog/models" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN"
```

Torve backend `data` থেকে cards বানাবে। এই endpoint-এ user ID লাগে না। প্রতিটি card-এর `id` একইভাবে model picker ও inference request-এ ব্যবহার করুন।

| Field | কী দেখাবেন |
| --- | --- |
| `id`, `name`, `description` | স্থায়ী model ID, নাম ও বর্ণনা |
| `context_length`, `max_output_tokens` | Context window ও output limit আলাদা করে |
| `tool_calling`, `vision_input` | Tool calling এবং image input support |
| `input_modalities`, `output_modalities` | Text, image, audio, video ও অন্যান্য input/output |
| `modality_pairs` | `text_to_image`, `image_to_text` ইত্যাদি দিয়ে কার্ড গ্রুপ করুন। নির্দিষ্ট endpoint কোন জোড়া নেয় তা আলাদাভাবে যাচাই করুন। |
| `model_type`, `inference_endpoints` | Torve কোন form দেখাবে এবং কোন Rotakey path-এ request পাঠাবে তা নির্ধারণ করুন। |
| `pricing` | OpenRouter-এর প্রকাশিত USD rates |
| `supported_parameters`, `endpoints`, `supported_voices` | Catalog-এ থাকলে model settings, API paths ও voices |
| `upstream_metadata` | OpenRouter-এর সম্পূর্ণ public model record। Parameter count বা অন্য field প্রকাশিত থাকলে এখানে পাওয়া যাবে। |

`null` মানে field-এর তথ্য জানা যায়নি। Text-এর `pricing.prompt` ও `pricing.completion` প্রতি token-এর USD rate। প্রতি million tokens দেখাতে decimal arithmetic দিয়ে ১,০০০,০০০ দিয়ে গুণ করুন। Audio, image ও video rates-এর unit আলাদাভাবে দেখান। Provider endpoint অনুযায়ী capability ও actual charge বদলাতে পারে।

Rotakey প্রায় প্রতি ৬ ঘণ্টায় OpenRouter catalog চেক করে। Torve একই token দিয়ে `GET /v1/catalog/status` poll করতে পারে। `revision` বদলালে `/v1/catalog/models` আবার নিয়ে cards ও revision একসঙ্গে save করুন।

- `checked_at` সর্বশেষ সফল check। `changed_at` সর্বশেষ catalog পরিবর্তন।
- `next_check_at` পরের check-এর আনুমানিক সময়।
- `changes.added`, `changes.updated`, `changes.removed` আগের revision-এর তুলনায় পরিবর্তন দেখায়। মাঝের revision বাদ পড়লেও পুরো snapshot দিয়ে তালিকা replace করা যায়।
- Refresh ব্যর্থ হলে সর্বশেষ সফল তালিকা থাকে। `stale` ও `last_refresh_failed` দিয়ে status দেখান।

এই catalog public discovery-এর জন্য। User key তৈরি হলে পরের ধাপের endpoint দিয়ে ওই user-এর উপলব্ধ মডেল যাচাই করুন।

Decisions, Extractions, Embeddings, Rerank, Image, Video, Speech ও Transcription-এর আলাদা API schema আছে। Model card-এর `inference_endpoints` দেখে সেই API-এর request body পাঠান। Endpoint table ও Decider-এর sample call দেখুন। [Torve model catalog API](TORVE-MODEL-CATALOG.md#call-the-endpoint-the-card-advertises)

Business model call মূল **Requests** পেজে `Business · Torve` নামে দেখা যায়। Global body capture চালু থাকলে request ও response body encrypted অবস্থায় সেভ হয়। Key provisioning ও Business management এই body capture-এর বাইরে।

### Catalog webhook

Rotakey Admin-এ **Business → Torve → Connection → Catalog webhook** খুলুন।
Callback URL এবং receiver-এ configured signing secret দিয়ে **Verify & Save**
চাপুন। Rotakey বর্তমান catalog revision-এর signed event পাঠায়। Receiver 2xx
ও `{"ok":true,"eventId":"<received event_id>"}` পাঠালে URL সেভ হয়। একই host-এ
URL বদলাতে saved secret আবার দিতে হয় না।
Torve-এর নিজস্ব registration flow প্রথমবার দুই পাশের shared secret সেট করে দিতে পারে।

Torve-তে public HTTPS callback বানান। Business token দিয়ে একবার `PUT /v1/catalog/webhook` করুন। Body-তে callback-এর `url` ও কমপক্ষে ৩২ byte-এর shared `secret` দিন।

```bash
curl --fail-with-body -X PUT "$ROTAKEY_BUSINESS_URL/v1/catalog/webhook" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN" \
  -H "Content-Type: application/json" \
  --data '{"url":"https://torve.example/api/rotakey/catalog","secret":"<a-random-secret-at-least-32-bytes>"}'
```

Rotakey প্রথমবার বর্তমান revision এবং তারপর catalog বদলালে `catalog.updated` পাঠায়। Torve raw body পরিবর্তনের আগে `X-Rotakey-Timestamp` এবং `X-Rotakey-Signature` যাচাই করবে। Signature হলো `sha256=` + hex HMAC-SHA256, যেখানে signed bytes হলো timestamp, একটি dot এবং ঠিক যে raw body পেয়েছে। Timestamp-এর জন্য পাঁচ মিনিটের acceptance window এবং signature-এর জন্য constant-time comparison ব্যবহার করুন। Business ID যাচাই করে event ID দিয়ে duplicate delivery সামলান। Event পেলে Torve `GET /v1/catalog/models` থেকে সর্বশেষ snapshot নিয়ে আগের cards replace করবে। Durable job enqueue বা sync সফল হলে 2xx ফেরত দিন। ব্যর্থ delivery-তে Rotakey প্রায় পাঁচ মিনিট পর retry করে। Receiver বন্ধ থাকলে সর্বশেষ revision-এ পৌঁছানোই যথেষ্ট। দুই সার্ভারের schedule মেলাতে হবে না।

`GET /v1/catalog/webhook` সর্বশেষ delivery status দেখায়। `DELETE /v1/catalog/webhook` webhook বন্ধ করে। Torve চাইলে `/v1/catalog/status` দিয়ে নিজের snapshot-এর revision মিলিয়ে নিতে পারে।

### Bring your own key (BYOK)

Torve backend authenticated Torve account থেকে স্থায়ী user ID নেবে। প্রতিটি কলের `X-Rotakey-User-Id` সেখান থেকে সেট করুন। Browser-এ Business token পাঠাবেন না।

| Method ও path | কাজ |
| --- | --- |
| `PUT /v1/byok` | `{"base_url":"https://provider.example/v1","api_key":"..." }` পাঠান। Rotakey Bearer auth দিয়ে provider-এর `/models` পড়ে একই response-এ private `data` ফেরত দেয়। একই endpoint দিয়ে key replace করা যায়। |
| `GET /v1/byok` | ওই user-এর saved base URL ও private model catalog পড়ুন। |
| `GET /v1/models` | `X-Rotakey-Model-Source: byok` দিলে ওই user-এর private models পাবেন। |
| `POST /v1/chat/completions`, `/v1/responses`, `/v1/messages` | একই source header এবং private catalog-এর model ID দিয়ে inference পাঠান। Upstream provider যে endpoint ও features গ্রহণ করে সেগুলো ব্যবহার করুন। Rotakey stream ও reported usage relay করে। |
| `DELETE /v1/byok` | User key মুছলে Torve backend এখানেও DELETE করবে। Rotakey encrypted key ও private catalog delete করে। বারবার DELETE-এও 204 পাওয়া যায়। |

BYOK-এর জন্য আগে Torve-managed OpenRouter key তৈরি করতে হয় না। প্রতিটি business/user-এর জন্য একটি private provider connection থাকে। Key encrypted থাকে। Private models global catalog বা catalog webhook-এ যায় না। একই ID দুই catalog-এ থাকলে source header ঠিক করে কোনটি ব্যবহার হবে। BYOK call ব্যর্থ হলে OpenRouter key দিয়ে স্বয়ংক্রিয় replay হয় না। Upstream ইতিমধ্যে যে call পেয়েছে সে call deletion দিয়ে ফেরত নেওয়া যায় না। Base URL public HTTPS হতে হবে, এবং provider-কে OpenAI-style `GET /models` এবং চাওয়া inference endpoints দিতে হবে।

## ৩. Eligible user-এর জন্য key তৈরি করুন

Torve নিজের database-এ স্থায়ী opaque user ID রাখবে। প্রতিটি create operation-এ একটি positive USD limit এবং stable idempotency key পাঠাবে।

```bash
curl -i "$ROTAKEY_BUSINESS_URL/v1/keys" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN" \
  -H "Idempotency-Key: provision-user-123-first" \
  -H "Content-Type: application/json" \
  -d '{"external_user_id":"torve:user-123","limit":10,"limit_reset":"monthly"}'
```

Rotakey business-এর Management Key দিয়ে OpenRouter inference key তৈরি করে। সফল `201` response-এ `external_user_id`, Rotakey-এর `user_id`, upstream key-এর `data.hash` এবং plaintext `key` পাওয়া যায়। Torve এগুলো backend-এ save করবে। Key তৈরির সময় model inference লাগে না।

- `202` বা response হারিয়ে গেলে একই request body ও একই `Idempotency-Key` দিয়ে retry করুন। `202` হলে `Retry-After` মানুন।
- সফল operation-এর secret সীমিত সময়ের জন্য replay করা যায়। Key active থাকলে প্রথম ২৪ ঘণ্টার মধ্যে একই operation ব্যবহার করুন। সাধারণ GET থেকে plaintext key পাওয়া যায় না।
- `409` হলে existing user বা operation state পড়ুন। Key হারালে explicit rotation করুন।
- User-এর অনুমোদিত catalog পেতে `GET /v1/models`-এ Business token এবং `X-Rotakey-User-Id: torve:user-123` পাঠান। এই ID Torve-এর `external_user_id`।

## ৪. Model request পাঠান

SDK-তে OpenAI-compatible base URL হিসেবে Business base URL + `/v1` দিন। Anthropic SDK নিজে `/v1/messages` যোগ করলে শুধু Business base URL দিন। API credential হিসেবে Business token ও request header-এ Torve user ID দিন। Rotakey ওই user-এর active OpenRouter key দিয়ে request পাঠায়।

```bash
curl -i "$ROTAKEY_BUSINESS_URL/v1/responses" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN" \
  -H "X-Rotakey-User-Id: torve:user-123" \
  -H "Content-Type: application/json" \
  -d '{"model":"<catalog-model-id>","input":"Hello","stream":false}'
```

- Conversation-এর জন্য `/v1/chat/completions`, `/v1/responses` বা `/v1/messages` ব্যবহার করুন। Anthropic request-এ স্বাভাবিক version header ও body shape দিন।
- Image, video, transcription, speech, embeddings ও rerank-এর জন্য তাদের নিজস্ব endpoint ব্যবহার করুন। Capability দেখে endpoint বাছুন।
- Stream, tool events, native headers ও media body উপযুক্ত client দিয়ে পড়ুন। Audio response bytes হিসেবে গ্রহণ করুন।
- Files ও jobs যে user ও key version-এ তৈরি হয়েছে তার ownership ধরে রাখা হয়। User suspended, expired বা key revoked হলে সেই user-এর inference বন্ধ থাকবে।

## ৫. Usage ও খরচ দেখান

Response headers থেকে **`X-Request-ID`** রাখুন। Streaming হলে body পড়ার আগেই ID নেওয়া যায়। তারপর usage lookup করুন।

```bash
curl -i "$ROTAKEY_BUSINESS_URL/v1/requests/$REQUEST_ID/usage" \
  -H "Authorization: Bearer $ROTAKEY_BUSINESS_TOKEN" \
  -H "X-Rotakey-User-Id: torve:user-123"
```

এখানে provider-reported input/output, reasoning, cache ও media units যতটুকু পাওয়া যায়, actual `cost_usd`, settlement এবং delivery status ফেরত আসে। `202` হলে `Retry-After` মেনে poll করুন। Cost `"0"` হলে reported zero। `null` হলে cost জানা যায়নি।

- **Rotakey-observed usage:** `GET /v1/usage` দিয়ে business summary নিন। User, model ও date range দিয়ে filter করা যায়।
- **OpenRouter key-wide usage:** `GET /v1/keys/{hash}` দিয়ে upstream total দেখুন। সরাসরি OpenRouter calls এখানে ধরা পড়তে পারে। ওই calls-এর request-level হিসাব Rotakey-তে আসে না। একই traffic দুই total-এ থাকতে পারে, তাই totals যোগ করবেন না।

## ৬. পরিচালনার জন্য দরকারি endpoints

সব paths Business base URL-এর relative। প্রতিটি call-এ Business token লাগে।

| কাজ | Method ও path |
| --- | --- |
| Catalog ও sync status | `GET /v1/catalog/models`, `GET /v1/catalog/status` |
| User-এর available models | `GET /v1/models` + user ID header |
| Users ও key metadata | `GET /v1/users`, `GET /v1/users/{external_user_id}`, `GET /v1/keys`, `GET /v1/keys/{hash}` |
| Limit বা key status বদলানো | `PATCH /v1/keys/{hash}` |
| একই user-এর key rotate | `POST /v1/users/{external_user_id}/rotate-key` |
| Key revoke | `DELETE /v1/keys/{hash}` |
| Enabled workspace operations | `GET /v1/management/manifest` |

Business admin-এ Connection, Users, Usage, Activity ও Settings ট্যাব আছে। Connection-এ Catalog URL ও refresh status পাবেন। এই Business API scoped workspace operations চালায়। OpenRouter account billing ও organization administration OpenRouter-এ পরিচালিত হয়।

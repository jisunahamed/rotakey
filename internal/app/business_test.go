package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIntegrationBusinessBYOKAndCatalogWebhook(t *testing.T) {
	s := repairIntegrationServer(t)
	ctx := context.Background()
	t.Cleanup(func() { _ = s.redis.Del(ctx, partnerCatalogKey).Err() })
	cipher, err := s.vault.Encrypt([]byte("management"))
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"private", "another"} {
		workspace := fmt.Sprintf("10000000-0000-4000-8000-00000000002%d", i)
		if _, err := s.db.Exec(ctx, `INSERT INTO businesses(id,name,workspace_id,management_cipher,token_hash)
 VALUES($1,$1,$2,$3,$4)`, id, workspace, cipher, hashAPIKey("token-"+id)); err != nil {
			t.Fatal(err)
		}
	}
	secret := strings.Repeat("c", 32)
	catalog := updatePartnerCatalog(partnerCatalog{}, []partnerModelCard{{ID: "public/model"}}, time.Now().UTC())
	catalog.DetailsCheckedAt = catalog.CheckedAt
	if err := s.redis.Set(ctx, partnerCatalogKey, encodeBusinessJSON(catalog), 0).Err(); err != nil {
		t.Fatal(err)
	}
	var sends, calls int
	s.businessClient = &http.Client{Transport: businessTestTransport(func(r *http.Request) (*http.Response, error) {
		contentType := "application/json"
		status := 200
		var body string
		switch r.URL.String() {
		case "https://provider.example/v1/models":
			if r.Header.Get("Authorization") != "Bearer private-secret" {
				t.Error("discovery used incorrect authorization")
			}
			body = `{"data":[{"id":"private-model","context_length":32000}]}`
		case "https://provider.example/v1/responses", "https://provider.example/v1/messages", "https://provider.example/v1/chat/completions":
			calls++
			if r.Header.Get("Authorization") != "Bearer private-secret" || r.Header.Get("X-Rotakey-User-Id") != "" {
				t.Error("wrong upstream credential or leaked user ID")
			}
			contentType = "text/event-stream"
			body = "data: {\"id\":\"byok-gen\",\"usage\":{\"input_tokens\":10},\"output\":\"private answer\"}\n\n"
		case "https://torve.example/events":
			sends++
			if sends == 1 {
				status = 503
			}
			payload, _ := io.ReadAll(r.Body)
			mac := hmac.New(sha256.New, []byte(secret))
			_, _ = mac.Write([]byte(r.Header.Get("X-Rotakey-Timestamp") + "."))
			_, _ = mac.Write(payload)
			if r.Header.Get("X-Rotakey-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) ||
				!strings.Contains(string(payload), catalog.Revision) || strings.Contains(string(payload), "private-model") {
				t.Errorf("incorrect webhook message %s", payload)
			}
		default:
			t.Errorf("unexpected request to %s", r.URL)
			status = 404
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	mux := s.routes()
	call := func(expect int, method, business, user, path, body string) string {
		t.Helper()
		r := httptest.NewRequest(method, "/business/"+business+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer token-"+business)
		r.Header.Set("X-Rotakey-User-Id", user)
		r.Header.Set(businessSourceHeader, "byok")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != expect {
			t.Fatalf("%s %s: expected %d, got %d %s", method, path, expect, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "private-secret") {
			t.Fatal("private credential returned to caller")
		}
		return w.Body.String()
	}
	const settings = "/v1/byok"
	if result := call(200, "PUT", "private", "alice", settings, `{"api_key":"private-secret","base_url":"https://provider.example/v1"}`); !strings.Contains(result, "private-model") {
		t.Fatal("registration omitted discovered models")
	}
	var stored []byte
	if err := s.db.QueryRow(ctx, "SELECT secret_cipher FROM business_byok WHERE external_id='alice'").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	decrypted, err := s.vault.Decrypt(stored)
	if err != nil || string(decrypted) != "private-secret" || string(stored) == "private-secret" {
		t.Fatal("credential not encrypted correctly")
	}
	call(200, "GET", "private", "alice", "/v1/models", "")
	if result := call(200, "GET", "private", "alice", "/v1/users", ""); !strings.Contains(result, `"active_user_count":1`) || !strings.Contains(result, `"byok_configured":true`) {
		t.Fatalf("private connection not visible in Business users: %s", result)
	}
	call(404, "GET", "private", "bob", "/v1/models", "")
	call(404, "GET", "another", "alice", settings, "")
	call(404, "POST", "private", "alice", "/v1/responses", `{"model":"public/model"}`)
	for _, path := range []string{"/v1/messages", "/v1/responses", "/v1/chat/completions"} {
		if result := call(200, "POST", "private", "alice", path, `{"model":"private-model","stream":true}`); !strings.Contains(result, "private answer") {
			t.Fatal("private provider's stream missing")
		}
	}
	call(204, "DELETE", "private", "alice", settings, "")
	call(204, "DELETE", "private", "alice", settings, "")
	if result := call(200, "GET", "private", "alice", "/v1/users/alice", ""); !strings.Contains(result, `"byok_configured":false`) {
		t.Fatalf("deleted credential still visible in Business users: %s", result)
	}
	call(404, "POST", "private", "alice", "/v1/responses", `{"model":"private-model"}`)
	if calls != 3 {
		t.Fatalf("unexpected upstream inference count %d", calls)
	}
	const webhook = "/v1/catalog/webhook"
	call(200, "PUT", "private", "alice", webhook, fmt.Sprintf(`{"url":"https://torve.example/events","secret":%q}`, secret))
	s.deliverCatalogWebhooks(ctx)
	s.deliverCatalogWebhooks(ctx)
	if sends != 1 {
		t.Fatal("failed webhook ignored retry schedule")
	}
	if _, err := s.db.Exec(ctx, "UPDATE business_catalog_webhooks SET next_attempt_at=NOW()"); err != nil {
		t.Fatal(err)
	}
	s.deliverCatalogWebhooks(ctx)
	s.deliverCatalogWebhooks(ctx)
	if sends != 2 || !strings.Contains(call(200, "GET", "private", "alice", webhook, ""), catalog.Revision) {
		t.Fatal("successful webhook was not acknowledged")
	}
	// A new data check with the same cards still gets a signed notification.
	previousCheck := time.Now().UTC().Add(-time.Minute)
	previousCatalogCheck := previousCheck.Add(-time.Second)
	catalog.CheckedAt = &previousCatalogCheck
	catalog.DetailsCheckedAt = &previousCheck
	if _, err := s.db.Exec(ctx, "UPDATE business_catalog_webhooks SET delivered_at=NOW()-INTERVAL '2 minutes',next_attempt_at=NOW()"); err != nil {
		t.Fatal(err)
	}
	if err := s.savePartnerCatalog(ctx, catalog); err != nil {
		t.Fatal(err)
	}
	s.deliverCatalogWebhooks(ctx)
	s.deliverCatalogWebhooks(ctx)
	if sends != 3 {
		t.Fatalf("expected one notification for the new check, got %d total", sends)
	}
}

func TestIntegrationBusinessCatalogHistoryAndPublicIdentity(t *testing.T) {
	s := repairIntegrationServer(t)
	ctx := context.Background()
	_, err := s.db.Exec(ctx, `INSERT INTO businesses(id,name,workspace_id,management_cipher,token_hash)
 VALUES('catalog-test','Catalog test','10000000-0000-4000-8000-000000000010',$1,$2)`,
		[]byte("catalog-only"), hashAPIKey("catalog-test-token"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO providers(id,name,slug,base_url) VALUES('catalog-provider','Provider','catalog-provider','https://provider.example/v1')`,
		`INSERT INTO model_routes(id,provider_id,public_alias,upstream_model,capability_status) VALUES('provider-model','catalog-provider','upstream/model','provider-origin-model','catalog_verified'),('provider-only','catalog-provider','provider/only','provider-origin-only','catalog_verified')`,
	} {
		if _, err := s.db.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	cards, err := decodePartnerCatalog([]byte(`{"data":[{"id":"upstream/model","name":"Original","pricing":{"prompt":"0.000001"}},{"id":"upstream/second"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	cards[0].ProviderDetails = json.RawMessage(`{"data":{"id":"upstream/model","endpoints":[{"provider_name":"test"}]}}`)
	initial := updatePartnerCatalog(partnerCatalog{}, cards, time.Now().UTC())
	if err = s.savePartnerCatalog(ctx, initial); err != nil {
		t.Fatal(err)
	}
	writeIdentity := func(payload string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, "/api/admin/businesses/catalog-identity", strings.NewReader(payload))
		w := httptest.NewRecorder()
		s.updateBusinessCatalogIdentity(w, r)
		return w
	}
	if w := writeIdentity(`{"upstream_id":"upstream/model","public_id":"upstream/second"}`); w.Code != 409 {
		t.Fatalf("expected native ID collision, got %d %s", w.Code, w.Body)
	}
	if w := writeIdentity(`{"upstream_id":"upstream/model","public_id":"provider/only"}`); w.Code != 409 || !strings.Contains(w.Body.String(), "provider_model_id_conflict") {
		t.Fatalf("expected Provider ID collision, got %d %s", w.Code, w.Body)
	}
	if w := writeIdentity(`{"upstream_id":"upstream/model","public_id":"torve/model","public_name":"Public Model"}`); w.Code != 200 {
		t.Fatalf("alias update: %d %s", w.Code, w.Body)
	}
	if w := writeIdentity(`{"upstream_id":"upstream/second","public_id":"torve/model"}`); w.Code != 409 {
		t.Fatalf("expected alias collision, got %d %s", w.Code, w.Body)
	}
	r := httptest.NewRequest(http.MethodGet, "/business/catalog-test/v1/catalog/models", nil)
	r.Header.Set("Authorization", "Bearer catalog-test-token")
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"torve/model"`) || !strings.Contains(w.Body.String(), `"provider_name":"test"`) {
		t.Fatalf("published snapshot: %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "provider/only") {
		t.Fatalf("provider model leaked into Business catalog: %s", w.Body)
	}
	w = httptest.NewRecorder()
	s.handleModels(w, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "provider/only") || strings.Contains(w.Body.String(), "torve/model") {
		t.Fatalf("gateways did not keep separate catalogs: %d %s", w.Code, w.Body)
	}
	current, err := s.loadPartnerCatalog(ctx)
	if err != nil || current.Revision == initial.Revision {
		t.Fatalf("expected a persisted new revision: %v", err)
	}
	r = httptest.NewRequest(http.MethodGet, "/api/admin/businesses/catalog-models?revision="+initial.Revision, nil)
	w = httptest.NewRecorder()
	s.adminBusinessCatalogModels(w, r)
	if w.Code != 200 || strings.Contains(w.Body.String(), "torve/model") || !strings.Contains(w.Body.String(), "provider_name") {
		t.Fatalf("archive was not preserved: %d %s", w.Code, w.Body)
	}
	r = httptest.NewRequest(http.MethodGet, "/api/admin/businesses/catalog-test/audit", nil)
	r.SetPathValue("id", "catalog-test")
	w = httptest.NewRecorder()
	s.businessAuditList(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "business.catalog.snapshot_served") ||
		!strings.Contains(w.Body.String(), current.Revision) || !strings.Contains(w.Body.String(), "business.catalog.identity_updated") {
		t.Fatalf("catalog audit was not recorded: %d %s", w.Code, w.Body)
	}
	input := map[string]any{"model": "torve/model", "models": []any{"upstream/second", "torve/model"}}
	changed, err := s.rewriteBusinessRequestModels(ctx, input, false)
	if err != nil || !changed || input["model"] != "upstream/model" || input["models"].([]any)[1] != "upstream/model" {
		t.Fatalf("alias request did not resolve: %v %v", input, err)
	}
	rules, err := s.effectiveBusinessCatalogIdentities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id, model := businessPublicCatalogItem(cards[0].Metadata, rules)
	if id != "torve/model" || !strings.Contains(string(model), "Public Model") {
		t.Fatalf("user catalog did not publish the alias: %s", model)
	}
	if w := writeIdentity(`{"upstream_id":"upstream/model","public_id":"","public_name":""}`); w.Code != 200 {
		t.Fatalf("reset failed: %d %s", w.Code, w.Body)
	}
	current, err = s.loadPartnerCatalog(ctx)
	if err != nil || current.Revision != initial.Revision {
		t.Fatalf("reset did not restore original snapshot: %v", err)
	}
}

func TestIntegrationAdminCatalogWebhookSavesOnlyAfterVerifiedDelivery(t *testing.T) {
	s := repairIntegrationServer(t)
	ctx := context.Background()
	if _, err := s.db.Exec(ctx, `INSERT INTO businesses(id,name,workspace_id,management_cipher)
 VALUES('verify-hook','Verify hook','10000000-0000-4000-8000-000000000031', ''::bytea)`); err != nil {
		t.Fatal(err)
	}
	catalog := updatePartnerCatalog(partnerCatalog{}, []partnerModelCard{{ID: "public/model"}}, time.Now().UTC())
	if err := s.redis.Set(ctx, partnerCatalogKey, encodeBusinessJSON(catalog), 0).Err(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.redis.Del(ctx, partnerCatalogKey).Err() })
	secret := strings.Repeat("s", 32)
	var deliveries int
	s.businessClient = &http.Client{Transport: businessTestTransport(func(r *http.Request) (*http.Response, error) {
		deliveries++
		raw, _ := io.ReadAll(r.Body)
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(r.Header.Get("X-Rotakey-Timestamp") + "."))
		_, _ = mac.Write(raw)
		if !strings.Contains(string(raw), catalog.Revision) || r.Header.Get("X-Rotakey-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
			t.Error("test delivery used wrong catalog or signing secret")
		}
		status := 200
		if r.URL.Path == "/reject" {
			status = 401
		}
		body := []byte("{}")
		if r.URL.Path != "/wrong-ack" {
			body = encodeBusinessJSON(map[string]any{"ok": true, "eventId": "verify-hook:" + catalog.Revision})
		}
		if r.URL.Path == "/sync-failed" {
			body = encodeBusinessJSON(map[string]any{
				"ok": true, "eventId": "verify-hook:" + catalog.Revision,
				"syncResult": map[string]string{"error": "catalog unavailable"},
			})
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
	call := func(method, path, signingSecret string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "/api/admin/businesses/verify-hook/catalog-webhook", bytes.NewReader(encodeBusinessJSON(map[string]string{"url": "https://torve.example" + path, "secret": signingSecret})))
		r.SetPathValue("id", "verify-hook")
		w := httptest.NewRecorder()
		s.adminBusinessCatalogWebhook(w, r)
		if w.Code != want {
			t.Fatalf("expected HTTP %d, got %d %s", want, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	call("PUT", "/reject", secret, 422)
	call("PUT", "/wrong-ack", secret, 422)
	call("PUT", "/sync-failed", secret, 422)
	if status := call("GET", "", "", 200); !strings.Contains(status, `"enabled":false`) {
		t.Fatal("failed verification created a webhook")
	}
	call("PUT", "/accepted", "", 400)
	call("PUT", "/accepted", secret, 200)
	call("PUT", "/reject", "", 422)
	if status := call("GET", "", "", 200); !strings.Contains(status, "/accepted") || strings.Contains(status, secret) {
		t.Fatal("failed verification replaced the prior webhook or exposed the signing secret")
	}
	call("PUT", "/new", "", 200)
	s.deliverCatalogWebhooks(ctx)
	if deliveries != 6 {
		t.Fatalf("unexpected delivery count %d", deliveries)
	}
}

type businessTestTransport func(*http.Request) (*http.Response, error)

func (t businessTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }

func TestBusinessRoutesRejectUnauthenticatedAndUnknownOperations(t *testing.T) {
	mux := (&Server{}).routes()
	r := httptest.NewRequest("POST", "/business/biz_test/v1/messages", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 401 || !strings.Contains(w.Body.String(), `"type":"authentication_error"`) {
		t.Fatalf("unexpected response %d %s", w.Code, w.Body.String())
	}
	for _, path := range []string{"/v1/credits", "/v1/organizations", "/v1/keys", "/v1/management/keys", "/v1/files/../keys", "/v1/files/%2fkeys"} {
		if _, ok := findBusinessInferenceRoute("GET", path); ok {
			t.Errorf("unrelated inference route accepted: %s", path)
		}
	}
	for _, path := range []string{"v1/files/../keys", "v1//keys", `v1/files/a\b`} {
		if validBusinessPath(path) {
			t.Errorf("invalid path accepted: %s", path)
		}
	}
}

func TestBusinessHeadersPreserveProtocolAndStripCredentials(t *testing.T) {
	request, e := businessUpstream(context.Background(), "POST", "/v1/messages", nil, []byte("upstream-user-key"), strings.NewReader("{}"))
	if e != nil {
		t.Fatal(e)
	}
	headers := http.Header{}
	for name, value := range map[string]string{"Authorization": "Bearer incoming", "X-Api-Key": "incoming-secret", "X-Rotakey-User-Id": "customer", "Anthropic-Version": "2023-06-01", "Anthropic-Beta": "files-api-2025-04-14", "X-Session-Id": "session", "X-OpenRouter-Cache": "true"} {
		headers.Set(name, value)
	}
	forwardBusinessInferenceHeaders(request.Header, headers)
	if request.Header.Get("Authorization") != "Bearer upstream-user-key" || request.Header.Get("X-Api-Key") != "" || request.Header.Get("X-Rotakey-User-Id") != "" {
		t.Fatal("incoming business identity leaked upstream")
	}
	if request.Header.Get("Anthropic-Beta") == "" || request.Header.Get("X-Session-Id") != "session" || request.Header.Get("X-OpenRouter-Cache") != "true" {
		t.Fatal("native controls omitted")
	}
}

func TestIntegrationBusinessIsolationProvisioningAndStreaming(t *testing.T) {
	s := repairIntegrationServer(t)
	ctx := context.Background()
	if err := s.redis.Del(ctx, partnerCatalogKey, partnerCatalogKey+":refresh").Err(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.redis.Del(ctx, partnerCatalogKey, partnerCatalogKey+":refresh").Err() })
	for i, id := range []string{"a", "b"} {
		cipher, e := s.vault.Encrypt([]byte("management-" + id))
		if e != nil {
			t.Fatal(e)
		}
		workspace := fmt.Sprintf("10000000-0000-4000-8000-00000000000%d", i+1)
		if _, e = s.db.Exec(ctx, `INSERT INTO businesses(id,name,workspace_id,management_cipher,token_hash) VALUES($1,$1,$2,$3,$4)`, id, workspace, cipher, hashAPIKey("token-"+id)); e != nil {
			t.Fatal(e)
		}
	}
	var creations, inference atomic.Int32
	var firstWire atomic.Value
	for _, sql := range []string{
		`INSERT INTO providers(id,name,slug,base_url) VALUES('separate-provider','Provider','separate-provider','https://provider.example/v1')`,
		`INSERT INTO model_routes(id,provider_id,public_alias,upstream_model,capability_status) VALUES('overlapping-model','separate-provider','x/model','provider-target','catalog_verified')`,
	} {
		if _, err := s.db.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	s.businessClient = &http.Client{Transport: businessTestTransport(func(r *http.Request) (*http.Response, error) {
		headers := http.Header{"Content-Type": {"application/json"}}
		var response string
		switch r.URL.Path {
		case "/api/v1/models":
			if r.Header.Get("Authorization") != "" || r.URL.Query().Get("output_modalities") != "all" {
				t.Error("public catalog sent credentials or omitted modalities")
			}
			response = `{"data":[{"id":"x/model"},{"id":"x/vision","name":"Vision","architecture":{"input_modalities":["text","image"]},"supported_parameters":["tools"],"context_length":1000000,"pricing":{"prompt":"0.000001"}}]}`
		case "/api/v1/keys":
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer management-") {
				t.Errorf("wrong management auth")
			}
			incoming, e := io.ReadAll(r.Body)
			if e != nil {
				return nil, e
			}
			var body map[string]any
			if json.Unmarshal(incoming, &body) != nil || body["limit"] != float64(10) {
				t.Errorf("incorrect provisioning upstream body: %s", incoming)
			}
			workspace, _ := body["workspace_id"].(string)
			suffix := workspace[len(workspace)-1:]
			creations.Add(1)
			response = fmt.Sprintf(`{"key":"upstream-user-%s","data":{"hash":"hash-%s","workspace_id":"%s","limit":10}}`, suffix, suffix, workspace)
		case "/api/v1/messages", "/api/v1/chat/completions", "/api/v1/responses":
			n := inference.Add(1)
			if r.URL.Host != "openrouter.ai" || r.Header.Get("Authorization") != "Bearer upstream-user-1" {
				t.Error("inference escaped the Business upstream or used the wrong user")
			}
			raw, _ := io.ReadAll(r.Body)
			firstWire.Store(string(raw))
			response = fmt.Sprintf("data: {\"id\":\"gen-%d\",\"usage\":{\"input_tokens\":12,\"output_tokens\":0,\"cost\":0},\"delta\":{\"thinking\":\"hello\"}}\n\n", n)
			headers.Set("Content-Type", "text/event-stream")
		case "/api/v1/models/user":
			if r.URL.Query().Get("output_modalities") != "all" {
				t.Error("catalog excluded modalities")
			}
			response = `{"data":[{"id":"x/audio","architecture":{"output_modalities":["speech"]}}]}`
		case "/api/v1/files":
			response = `{"data":{"id":"file-a","status":"ready"}}`
		case "/api/v1/files/file-a":
			response = `{"id":"file-a","status":"ready"}`
		case "/api/v1/keys/hash-1":
			if r.Method != "DELETE" {
				t.Errorf("unexpected key method %s", r.Method)
			}
			response = `{"deleted":true}`
		default:
			t.Errorf("Unexpected upstream path %s", r.URL.Path)
			return nil, fmt.Errorf("unexpected request")
		}
		return &http.Response{StatusCode: 200, Header: headers, Body: io.NopCloser(strings.NewReader(response))}, nil
	})}
	mux := s.routes()
	call := func(b, token, method, path, body, idem string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/business/"+b+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer token-"+token)
		r.Header.Set("X-Rotakey-User-Id", "customer-1")
		r.Header.Set("Idempotency-Key", idem)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	create := `{"external_user_id":"customer-1","limit":10}`
	catalogRequest := httptest.NewRequest("GET", "/business/a/v1/catalog/models", nil)
	catalogRequest.Header.Set("Authorization", "Bearer token-a")
	catalog := httptest.NewRecorder()
	mux.ServeHTTP(catalog, catalogRequest)
	if catalog.Code != 200 || !strings.Contains(catalog.Body.String(), `"vision_input":true`) || creations.Load() != 0 {
		t.Fatalf("catalog should work before provisioning: %d %s", catalog.Code, catalog.Body.String())
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			w := call("a", "a", "POST", "/v1/keys", create, "concurrent-create")
			if w.Code != 201 && w.Code != 202 {
				t.Errorf("provision returned %d %s", w.Code, w.Body.String())
			}
		})
	}
	wg.Wait()
	for range 2 {
		w := call("a", "a", "POST", "/v1/keys", create, "concurrent-create")
		if w.Code != 201 || !strings.Contains(w.Body.String(), "upstream-user-1") {
			t.Fatalf("replay failed: %d %s", w.Code, w.Body.String())
		}
	}
	if creations.Load() != 1 || inference.Load() != 0 {
		t.Fatal("provisioning made duplicate or inference call")
	}
	w := call("b", "b", "POST", "/v1/keys", create, "concurrent-create")
	if w.Code != 201 || !strings.Contains(w.Body.String(), "upstream-user-2") {
		t.Fatalf("second business failed: %d %s", w.Code, w.Body.String())
	}
	if w := call("b", "a", "GET", "/v1/users", "", ""); w.Code != 401 {
		t.Fatalf("cross-business token got %d", w.Code)
	}
	if w := call("b", "b", "GET", "/v1/keys/hash-1", "", ""); w.Code != 404 {
		t.Fatalf("cross-business key got %d", w.Code)
	}
	wire := `{"model":"x/model","stream":true,"thinking":{"type":"adaptive"},"tools":[{"name":"test"}]}`
	for i, path := range []string{"/v1/messages", "/v1/chat/completions", "/v1/responses"} {
		capture := i > 0
		if _, e := s.db.Exec(ctx, `UPDATE app_settings SET capture_all_requests=$1 WHERE id=1`, capture); e != nil {
			t.Fatal(e)
		}
		w := call("a", "a", "POST", path, wire, "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), "thinking") || firstWire.Load() != wire {
			t.Fatalf("stream input/output changed for %s: %d %s", path, w.Code, w.Body.String())
		}
		id := w.Header().Get("X-Request-ID")
		var model, provider, user string
		var input int64
		var request, response []byte
		if err := s.db.QueryRow(ctx, `SELECT model_alias,provider_name,credential_label,input_tokens,request_body_cipher,response_body_cipher FROM request_logs WHERE request_id=$1`, id).Scan(&model, &provider, &user, &input, &request, &response); err != nil {
			t.Fatal(err)
		}
		if model != "x/model" || !strings.HasPrefix(provider, "Business · ") || user != "customer-1" || input != 12 {
			t.Fatalf("business log metadata missing: %s %s %s %d", model, provider, user, input)
		}
		if capture {
			rawRequest, err := s.vault.Decrypt(request)
			if err != nil || string(rawRequest) != wire {
				t.Fatalf("request body capture failed: %v", err)
			}
			rawResponse, err := s.vault.Decrypt(response)
			if err != nil || string(rawResponse) != w.Body.String() {
				t.Fatalf("stream capture failed: %v", err)
			}
		} else if len(request) != 0 || len(response) != 0 {
			t.Fatal("business bodies were stored while capture was disabled")
		}
		if w = call("b", "b", "GET", "/v1/requests/"+id+"/usage", "", ""); w.Code != 404 {
			t.Fatalf("cross-business usage got %d", w.Code)
		}
		if w = call("a", "a", "GET", "/v1/requests/"+id+"/usage", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"cost_usd":"0"`) {
			t.Fatalf("usage lost reported zero: %d %s", w.Code, w.Body.String())
		}
	}
	if w = call("a", "a", "GET", "/v1/models", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "x/audio") {
		t.Fatalf("catalog missing media: %d %s", w.Code, w.Body.String())
	}
	if w = call("a", "a", "GET", "/v1/usage", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"request_count":3`) {
		t.Fatalf("summary: %d %s", w.Code, w.Body.String())
	}
	if w = call("a", "a", "POST", "/v1/files", "{}", ""); w.Code != 200 {
		t.Fatalf("file creation: %d %s", w.Code, w.Body.String())
	}
	if w = call("b", "b", "GET", "/v1/files/file-a", "", ""); w.Code != 404 {
		t.Fatalf("cross-business file: %d %s", w.Code, w.Body.String())
	}
	if w = call("a", "a", "GET", "/v1/files/file-a", "", ""); w.Code != 200 {
		t.Fatalf("owned file: %d %s", w.Code, w.Body.String())
	}
	if w = call("a", "a", "POST", "/v1/guardrails", "{}", ""); w.Code != 403 {
		t.Fatalf("guardrail write without scope: %d", w.Code)
	}
	if w = call("a", "a", "DELETE", "/v1/keys/hash-1", "", ""); w.Code != 200 {
		t.Fatalf("revoke failed: %d %s", w.Code, w.Body.String())
	}
	if w = call("a", "a", "POST", "/v1/keys", create, "concurrent-create"); w.Code != 409 || strings.Contains(w.Body.String(), "upstream-user-1") {
		t.Fatalf("revoked key secret remained replayable: %d", w.Code)
	}
	var logs int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM request_logs`).Scan(&logs); err != nil || logs != 3 {
		t.Fatalf("expected only three model request logs, got %d: %v", logs, err)
	}
}

func TestBusinessTokenValidationInputs(t *testing.T) {
	if !validBusinessLimit(0.001) || validBusinessLimit(0) || validBusinessLimit(-1) {
		t.Fatal("spend limit validation wrong")
	}
	if !validBusinessExternalID("torve:user-123") || validBusinessExternalID("alice/bob") {
		t.Fatal("external ID validation wrong")
	}
	raw := []byte(`{"data":[{"workspace_id":"1111"},{"workspace_id":"2222"}]}`)
	if businessWorkspaceEnvelope(raw, "1111") {
		t.Fatal("mixed workspace response accepted")
	}

}

func TestIntegrationBusinessUncertainCreateReconcilesOrphan(t *testing.T) {
	s := repairIntegrationServer(t)
	ctx := context.Background()
	workspace := "20000000-0000-4000-8000-000000000001"
	cipher, e := s.vault.Encrypt([]byte("management"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.db.Exec(ctx, `INSERT INTO businesses(id,name,workspace_id,management_cipher,token_hash) VALUES('uncertain','Test',$1,$2,$3)`, workspace, cipher, hashAPIKey("test-business-token")); e != nil {
		t.Fatal(e)
	}
	var name string
	var createCalls, deleteCalls int
	s.businessClient = &http.Client{Transport: businessTestTransport(func(r *http.Request) (*http.Response, error) {
		data := `{"data":[]}`
		status := http.StatusOK
		switch r.Method {
		case "POST":
			createCalls++
			var payload struct{ Name string }
			if e := json.NewDecoder(r.Body).Decode(&payload); e != nil {
				return nil, e
			}
			name = payload.Name
			return nil, fmt.Errorf("connection dropped after submission")
		case "GET":
			if r.URL.Query().Get("workspace_id") != workspace {
				t.Error("reconciliation missing workspace")
			}
			if r.URL.Query().Get("offset") == "0" {
				data = fmt.Sprintf(`{"data":[{"name":%q,"hash":"orphan-key","workspace_id":%q}]}`, name, workspace)
			}
		case "DELETE":
			deleteCalls++
			if r.URL.Path != "/api/v1/keys/orphan-key" {
				t.Errorf("unexpected cleanup %s", r.URL.Path)
			}
			status = http.StatusNoContent
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
	mux := s.routes()
	invoke := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/business/uncertain/v1/keys", strings.NewReader(`{"external_user_id":"user-1","limit":1}`))
		r.Header.Set("Authorization", "Bearer test-business-token")
		r.Header.Set("Idempotency-Key", "same-uncertain-op")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	for range 2 {
		if w := invoke(); w.Code != 202 {
			t.Fatalf("ambiguous create: %d %s", w.Code, w.Body.String())
		}
	}
	if createCalls != 1 {
		t.Fatalf("ambiguous create was replayed %d times", createCalls)
	}
	if _, e = s.db.Exec(ctx, `UPDATE business_provisions SET updated_at=NOW()-INTERVAL '5 minutes' WHERE business_id='uncertain'`); e != nil {
		t.Fatal(e)
	}
	s.reconcileBusinessProvisions(ctx)
	if deleteCalls != 1 {
		t.Fatalf("orphan revocations: %d", deleteCalls)
	}
	if w := invoke(); w.Code != 409 {
		t.Fatalf("operation should be closed after orphan cleanup: %d %s", w.Code, w.Body.String())
	}
}

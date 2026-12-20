package app

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDealSelection(t *testing.T) {
	d := &Server{}
	s := &Server{deal: d}
	for _, tc := range []struct {
		url, key string
		deal     bool
	}{
		{"/v1/models", "deal_example", true}, {"/v1/chat/completions", "gw_test", false}, {"/business/v1/models", "deal_example", false}, {"/api/admin/providers", "deal_example", false}, {"/api/deal/providers", "", true},
	} {
		r := httptest.NewRequest("GET", tc.url, nil)
		r.Header.Set("Authorization", "Bearer "+tc.key)
		if (s.requestServer(r) == d) != tc.deal {
			t.Fatal(tc)
		}
	}
}

func TestIntegrationDeal(t *testing.T) {
	s := repairIntegrationServer(t)
	s.cfg.MaxRequestBytes = 1 << 20
	s.cfg.SessionTTL = time.Minute
	ctx := context.Background()
	d, err := s.openDeal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var schema string
	if err = d.db.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil || !strings.HasPrefix(schema, "repair_test_") || !strings.HasSuffix(schema, "_deal") {
		t.Fatal("unexpected schema", schema, err)
	}
	t.Cleanup(func() {
		d.db.Close()
		_, _ = s.db.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
	})
	s.deal = d
	s.handler = s.routes()
	for _, srv := range []*Server{s, d} {
		tag, key := "regular", "gw_test"
		if srv == d {
			tag, key = "discount", "deal_test"
		}
		if _, err = srv.db.Exec(ctx, "UPDATE app_settings SET gateway_key_hash=$1,routing_mode='model'", hashAPIKey(key)); err != nil {
			t.Fatal(err)
		}
		if _, err = srv.db.Exec(ctx, `INSERT INTO providers(id,name,slug,base_url) VALUES('prov','example','example','https://example.org');
 INSERT INTO model_routes(id,provider_id,public_alias,upstream_model,capability_status) VALUES('shared','prov','shared','`+tag+`','probe_verified'),('only','prov','`+tag+`','only','probe_verified')`); err != nil {
			t.Fatal(err)
		}
	}
	get := func(key, path string, want int) string {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %d: %s", path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	get("deal_bad", "/v1/models", 401)
	get("deal_test", "/api/deal/providers", 401)
	get("deal_test", "/v1/models/shared", 404)
	if _, err = d.loadRoutes(ctx, "shared"); err == nil {
		t.Fatal("unpriced route allowed")
	}
	for _, id := range []string{"shared", "only"} {
		r := httptest.NewRequest("PUT", "/", strings.NewReader(`{"buy":{"input_per_million_usd":0.123456},"sell":{"input_per_million_usd":0.25,"output_per_million_usd":0.8}}`))
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		d.handleDealPrices(w, r)
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	if body := get("gw_test", "/v1/models", 200); strings.Contains(body, "discount") || strings.Contains(body, "pricing") || !strings.Contains(body, "regular") {
		t.Fatal(body)
	}
	for _, path := range []string{"/v1/models", "/v1/models/discount"} {
		if body := get("deal_test", path, 200); strings.Contains(body, "regular") || strings.Contains(body, "0.123456") || !strings.Contains(body, "0.25") || !strings.Contains(body, "discount") {
			t.Fatal(body)
		}
	}
	get("gw_test", "/v1/deal/catalog", 401)
	get("deal_bad", "/v1/deal/catalog", 401)
	source := map[string]string{
		"context_window": "1000000", "max_output_tokens": "131072", "tools": "supported",
		"qubax_catalog": `{"capabilities":{"tools":true},"pricing_summary":{"benchmark_prompt_per_1m":1,"input_discount_pct":85},"discounted_liquidity_usd":1234,"supplier_secret":"private marker"}`,
	}
	if _, err := d.db.Exec(ctx, "UPDATE model_routes SET capability_profile=$1 WHERE id='only'", source); err != nil {
		t.Fatal(err)
	}
	body := get("deal_test", "/v1/deal/catalog", 200)
	for _, want := range []string{`"count":2`, `"id":"discount"`, `"context_window":1000000`, `"tool_calling":"supported"`, `"customer_discount_pct":{"input":75`, `"source_discount_pct":{"input":85`, `"discounted_capacity_usd":1234`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
	for _, hidden := range []string{"regular", "private marker", "0.123456", "supplier_secret"} {
		if strings.Contains(body, hidden) {
			t.Fatalf("private data in catalog: %s", hidden)
		}
	}
	get("gw_test", "/v1/models/discount", 404)
	get("deal_test", "/v1/models/regular", 404)
	for _, srv := range []*Server{s, d} {
		routes, err := srv.resolveRoutes(ctx, "shared", routingModeModel)
		if err != nil || len(routes) != 1 || (routes[0].Model.UpstreamModel == "discount") != (srv == d) {
			t.Fatal(routes, err)
		}
	}
	for _, srv := range []*Server{s, d} {
		tag, key := "regular", "gw_test"
		if srv == d {
			tag, key = "discount", "deal_test"
		}
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["model"] != tag || r.Header.Get("Authorization") != "Bearer "+tag {
				http.Error(w, "wrong route", 400)
				return
			}
			writeJSON(w, 200, map[string]any{"model": tag, "choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": tag + " answer"}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 2}})
		}))
		defer upstream.Close()
		secret, _ := srv.vault.Encrypt([]byte(tag))
		if _, err = srv.db.Exec(ctx, "UPDATE providers SET base_url=$1,allow_private_network=true", upstream.URL); err != nil {
			t.Fatal(err)
		}
		if _, err = srv.db.Exec(ctx, "INSERT INTO credentials(id,provider_id,label,secret_cipher,secret_suffix) VALUES($1,'prov','test',$2,'test')", tag, secret); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"shared","messages":[{"role":"user","content":"hello"}]}`))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), tag+" answer") {
			t.Fatal(tag, w.Code, w.Body.String())
		}
		rid := w.Header().Get("X-Request-ID")
		get(key, "/v1/requests/"+rid+"/usage", 200)
		if srv == d {
			get("gw_test", "/v1/requests/"+rid+"/usage", 404)
		}
	}
	r := httptest.NewRequest(http.MethodDelete, "/", nil)
	r.SetPathValue("id", "only")
	d.handleDealPrices(httptest.NewRecorder(), r)
	get("deal_test", "/v1/models/discount", 404)
	login := httptest.NewRecorder()
	csrf, err := s.createSession(login, ctx, "test-owner")
	if err != nil {
		t.Fatal(err)
	}
	rotate := httptest.NewRequest("POST", "/api/deal/access/rotate", nil)
	rotate.AddCookie(login.Result().Cookies()[0])
	rotate.Header.Set("X-CSRF-Token", csrf)
	result := httptest.NewRecorder()
	s.Handler().ServeHTTP(result, rotate)
	var response map[string]string
	if result.Code != 200 || json.Unmarshal(result.Body.Bytes(), &response) != nil || !strings.HasPrefix(response["gateway_key"], "deal_") {
		t.Fatal("rotation failed", result.Code)
	}
	get("deal_test", "/v1/models", 401)
	get(response["gateway_key"], "/v1/models", 200)
	get("gw_test", "/v1/models", 200)
}

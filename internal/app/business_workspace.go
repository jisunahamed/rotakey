package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

type businessWorkspaceRoute struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Write  bool   `json:"requires_workspace_writes"`
}

var businessWorkspaceRoutes = []businessWorkspaceRoute{
	{"GET", "/v1/workspaces/{workspace_id}", false},
	{"GET", "/v1/activity", false},
	{"GET", "/v1/guardrails", false},
	{"GET", "/v1/guardrails/{id}", false},
	{"POST", "/v1/guardrails", true},
	{"PATCH", "/v1/guardrails/{id}", true},
	{"DELETE", "/v1/guardrails/{id}", true},
	{"GET", "/v1/presets", false},
	{"GET", "/v1/presets/{id}", false},
	{"PATCH", "/v1/presets/{slug}", true},
	{"DELETE", "/v1/presets/{slug}", true},
	{"POST", "/v1/presets/{slug}/restore", true},
	{"POST", "/v1/presets/{slug}/chat/completions", true},
	{"POST", "/v1/presets/{slug}/responses", true},
	{"POST", "/v1/presets/{slug}/messages", true},
}

func matchBusinessPattern(pattern, path string) bool {
	expected, actual := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(expected) != len(actual) {
		return false
	}
	for i, p := range expected {
		if strings.HasPrefix(p, "{") {
			if !businessKeyHash.MatchString(actual[i]) {
				return false
			}
			continue
		}
		if p != actual[i] {
			return false
		}
	}
	return true
}

func (s *Server) manageBusinessWorkspace(w http.ResponseWriter, r *http.Request, b businessProfile, p string) {
	path := "/" + p
	var matched *businessWorkspaceRoute
	for i := range businessWorkspaceRoutes {
		route := &businessWorkspaceRoutes[i]
		if route.Method == r.Method && matchBusinessPattern(route.Path, path) {
			matched = route
			break
		}
	}
	if matched == nil {
		businessNotFound(w)
		return
	}
	if matched.Write && !b.Writes {
		writeError(w, 403, "workspace_writes_disabled", "Workspace settings writes require admin authorization.")
		return
	}
	if strings.HasPrefix(path, "/v1/workspaces/") && path != "/v1/workspaces/"+b.Workspace {
		businessNotFound(w)
		return
	}
	if strings.HasPrefix(path, "/v1/guardrails/") {
		// Verify the resource independently before forwarding. The configured key
		// may have more permissions than this gateway endpoint grants.
		status, raw, e := s.businessManagement(r.Context(), b, "GET", path, nil, nil)
		if e != nil || status != 200 || !businessWorkspaceEnvelope(raw, b.Workspace) {
			businessNotFound(w)
			return
		}
	}
	var body []byte
	if matched.Write && r.Method != "DELETE" {
		var input map[string]json.RawMessage
		if decodeJSON(w, r, 256<<10, &input) != nil {
			return
		}
		if input == nil {
			writeError(w, 400, "invalid_request", "Send a JSON object.")
			return
		}
		if r.Method == "POST" {
			input["workspace_id"] = encodeBusinessJSON(b.Workspace)
		} else {
			delete(input, "workspace_id")
		}
		body = encodeBusinessJSON(input)
	}
	query := url.Values{}
	if !strings.HasPrefix(path, "/v1/workspaces/") {
		query.Set("workspace_id", b.Workspace)
	}
	if path == "/v1/activity" {
		query.Set("group_by", "workspace")
		if hash := r.URL.Query().Get("api_key_hash"); hash != "" {
			if _, err := s.findBusinessKey(r.Context(), b.ID, "", hash); err != nil {
				businessNotFound(w)
				return
			}
			query.Set("api_key_hash", hash)
		}
	}
	for _, field := range []string{"date", "limit", "offset", "cursor"} {
		if value := r.URL.Query().Get(field); value != "" {
			query.Set(field, value)
		}
	}
	status, data, e := s.businessManagement(r.Context(), b, r.Method, path, query, body)
	if e != nil {
		writeError(w, 502, "upstream_unavailable", "OpenRouter workspace operation could not be confirmed.")
		return
	}
	if status/100 == 2 && r.Method == "GET" && !strings.HasPrefix(path, "/v1/workspaces/") {
		if !businessWorkspaceEnvelope(data, b.Workspace) {
			writeError(w, 502, "workspace_scope_unverified", "OpenRouter did not identify the response as belonging to this workspace.")
			return
		}
	}
	s.logBusiness(r.Context(), b.ID, r.Method+" "+matched.Path, "", status)
	if len(data) == 0 {
		w.WriteHeader(status)
		return
	}
	writeBusinessRaw(w, status, data)
}

func businessWorkspaceEnvelope(raw []byte, workspace string) bool {
	belongs := func(value any) bool {
		item, ok := value.(map[string]any)
		if !ok {
			return false
		}
		id, _ := item["workspace_id"].(string)
		return strings.EqualFold(id, workspace)
	}
	envelope, e := decodeJSONMap(raw)
	if e != nil {
		return false
	}
	switch value := envelope["data"].(type) {
	case []any:
		return !slices.ContainsFunc(value, func(item any) bool { return !belongs(item) })
	case map[string]any:
		return belongs(value)
	default:
		return belongs(envelope)
	}
}

func (s *Server) businessLoop(ctx context.Context) {
	timer := time.NewTicker(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.reconcileBusinessProvisions(ctx)
			s.reconcileBusinessUsage(ctx)
		}
	}
}

func (s *Server) reconcileBusinessProvisions(ctx context.Context) {
	_, _ = s.db.Exec(ctx, `UPDATE business_provisions SET response_cipher=NULL WHERE response_cipher IS NOT NULL AND updated_at<NOW()-INTERVAL '24 hours'`)
	type operation struct {
		business, name string
		idem           []byte
	}
	rows, e := s.db.Query(ctx, `SELECT business_id,upstream_name,idempotency_hash FROM business_provisions
 WHERE state IN ('creating','pending_reconciliation') AND updated_at<NOW()-INTERVAL '2 minutes' ORDER BY updated_at LIMIT 20`)
	if e != nil {
		return
	}
	ops := []operation{}
	for rows.Next() {
		var op operation
		if rows.Scan(&op.business, &op.name, &op.idem) == nil {
			ops = append(ops, op)
		}
	}
	rows.Close()
	catalogs := map[string]map[string]map[string]any{}
	for _, op := range ops {
		work, cancel := context.WithTimeout(ctx, 40*time.Second)
		b, e := s.loadBusiness(work, op.business)
		if e == nil {
			keys, loaded := catalogs[b.ID]
			if !loaded {
				keys, e = s.listBusinessUpstreamKeys(work, b)
				if e == nil {
					catalogs[b.ID] = keys
				}
			}
			if e == nil {
				safe := true
				for hash, metadata := range keys {
					name, _ := metadata["name"].(string)
					if name != op.name && !strings.HasPrefix(name, op.name+" ") {
						continue
					}
					// Only an operation whose durable write never completed may have an orphan.
					status, _, e := s.businessManagement(work, b, "DELETE", "/v1/keys/"+url.PathEscape(hash), nil, nil)
					if e != nil || (status/100 != 2 && status != 404) {
						safe = false
					}
				}
				if safe {
					_, _ = s.db.Exec(work, `UPDATE business_provisions SET state='failed',updated_at=NOW() WHERE business_id=$1 AND idempotency_hash=$2 AND state IN ('creating','pending_reconciliation') AND updated_at<NOW()-INTERVAL '2 minutes'`, op.business, op.idem)
					s.logBusiness(work, b.ID, "key.provision_reconciled", op.name, 200)
				}
			}
		}
		cancel()
	}
	rows, e = s.db.Query(ctx, `SELECT business_id,hash FROM business_keys WHERE status='revocation_pending' ORDER BY created_at LIMIT 20`)
	if e != nil {
		return
	}
	var revocations [][2]string
	for rows.Next() {
		var key [2]string
		if rows.Scan(&key[0], &key[1]) == nil {
			revocations = append(revocations, key)
		}
	}
	rows.Close()
	for _, key := range revocations {
		if b, e := s.loadBusiness(ctx, key[0]); e == nil {
			s.revokeBusinessKey(ctx, b, key[1])
		}
	}
}

// Check mixed workspace inputs before forwarding native inference JSON. All
// scoped resources in a request must belong to the same user and key version.
func validBusinessWorkspaceInput(payload map[string]any, workspace string) bool {
	for _, id := range collectStringFields(payload, "workspace_id") {
		if !strings.EqualFold(id, workspace) {
			return false
		}
	}
	return true
}

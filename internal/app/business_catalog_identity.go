package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var businessPublicModelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]*(/[a-zA-Z0-9][a-zA-Z0-9_.:-]*)?$`)

type catalogExecutor interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

type catalogIdentity struct {
	ID   string `json:"public_id"`
	Name string `json:"public_name"`
}

func (card partnerModelCard) upstreamID() string {
	return valueOr(card.UpstreamID, card.ID)
}

func businessCatalogIdentities(ctx context.Context, db catalogExecutor) (map[string]catalogIdentity, error) {
	rows, err := db.Query(ctx, `SELECT upstream_id,COALESCE(public_id,''),public_name FROM business_catalog_identities`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	identities := map[string]catalogIdentity{}
	for rows.Next() {
		var source string
		var identity catalogIdentity
		if err := rows.Scan(&source, &identity.ID, &identity.Name); err != nil {
			return nil, err
		}
		identities[source] = identity
	}
	return identities, rows.Err()
}

func applyCatalogIdentities(cards []partnerModelCard, identities map[string]catalogIdentity) []partnerModelCard {
	native := make(map[string]bool, len(cards))
	for _, card := range cards {
		native[card.upstreamID()] = true
	}
	result := slices.Clone(cards)
	for i := range result {
		card := &result[i]
		card.ID, card.Name = card.upstreamID(), valueOr(card.UpstreamName, card.Name)
		card.UpstreamID, card.UpstreamName = "", ""
		identity := identities[card.ID]
		if identity.ID != "" && !native[identity.ID] {
			card.UpstreamID, card.ID = card.ID, identity.ID
		}
		if identity.Name != "" && identity.Name != card.Name {
			card.UpstreamName, card.Name = card.Name, identity.Name
		}
	}
	slices.SortFunc(result, func(a, b partnerModelCard) int { return strings.Compare(a.ID, b.ID) })
	return result
}

func (s *Server) updateBusinessCatalogIdentity(w http.ResponseWriter, r *http.Request) {
	var input struct {
		UpstreamID string `json:"upstream_id"`
		catalogIdentity
	}
	if err := decodeJSON(w, r, 8<<10, &input); err != nil {
		return
	}
	input.ID, input.Name = strings.TrimSpace(input.ID), strings.TrimSpace(input.Name)
	if input.ID == input.UpstreamID {
		input.ID = ""
	}
	if len(input.ID) > 255 || (input.ID != "" && (!businessPublicModelID.MatchString(input.ID) ||
		input.ID == "user" || strings.HasSuffix(input.ID, "/capabilities"))) || len(input.Name) > 256 {
		writeError(w, 400, "invalid_model_identity", "Use up to 255 characters for the ID (letters, numbers, dots, hyphens, underscores, colons and one optional slash) and up to 256 bytes for the name.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	release, err := s.lockPartnerCatalog(ctx)
	if err != nil {
		businessDBError(w)
		return
	}
	if release == nil {
		writeError(w, 409, "catalog_busy", "The catalog is being saved. Try again shortly.")
		return
	}
	defer release()
	catalog, err := s.loadPartnerCatalog(ctx)
	if err != nil {
		businessDBError(w)
		return
	}
	if !slices.ContainsFunc(catalog.Data, func(card partnerModelCard) bool { return card.upstreamID() == input.UpstreamID }) {
		businessNotFound(w)
		return
	}
	if input.ID != "" && slices.ContainsFunc(catalog.Data, func(card partnerModelCard) bool { return card.upstreamID() == input.ID }) {
		writeError(w, 409, "model_id_conflict", "This ID belongs to another OpenRouter model.")
		return
	}
	if input.ID != "" {
		var providerAlias bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM model_routes WHERE public_alias=$1)`, input.ID).Scan(&providerAlias); err != nil {
			businessDBError(w)
			return
		}
		if providerAlias {
			writeError(w, 409, "provider_model_id_conflict", "Providers already use this public ID. Choose a separate Business ID.")
			return
		}
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		businessDBError(w)
		return
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO business_catalog_identities(upstream_id,public_id,public_name)
 VALUES($1,NULLIF($2,''),$3) ON CONFLICT(upstream_id) DO UPDATE SET public_id=EXCLUDED.public_id,public_name=EXCLUDED.public_name`,
		input.UpstreamID, input.ID, input.Name)
	var constraint *pgconn.PgError
	if errors.As(err, &constraint) && constraint.Code == "23505" {
		writeError(w, 409, "model_id_conflict", "This public ID is assigned to another model.")
		return
	}
	if err != nil {
		businessDBError(w)
		return
	}
	identities, err := businessCatalogIdentities(ctx, tx)
	if err != nil {
		businessDBError(w)
		return
	}
	next := revisePartnerCatalog(catalog, applyCatalogIdentities(catalog.Data, identities), time.Now().UTC())
	if err = savePartnerCatalog(ctx, tx, next); err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO business_audit(business_id,action,subject,status,details)
 SELECT id,'business.catalog.identity_updated',$1,200,$2 FROM businesses`, input.UpstreamID,
			encodeBusinessJSON(map[string]any{"revision": next.Revision, "public_id": valueOr(input.ID, input.UpstreamID), "public_name": input.Name}))
	}
	if err != nil || tx.Commit(ctx) != nil {
		businessDBError(w)
		return
	}
	writeJSON(w, 200, map[string]string{"revision": next.Revision})
}

const effectiveCatalogAlias = `CASE WHEN COALESCE((SELECT metadata->'upstream_ids' ? rule.public_id
 FROM business_catalog_state WHERE singleton),FALSE) THEN NULL ELSE rule.public_id END`

func (s *Server) effectiveBusinessCatalogIdentities(ctx context.Context) (map[string]catalogIdentity, error) {
	rows, err := s.db.Query(ctx, `SELECT rule.upstream_id,COALESCE(`+effectiveCatalogAlias+`,''),rule.public_name
 FROM business_catalog_identities rule WHERE rule.public_id IS NOT NULL OR rule.public_name<>''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	identities := map[string]catalogIdentity{}
	for rows.Next() {
		var source string
		var identity catalogIdentity
		if err := rows.Scan(&source, &identity.ID, &identity.Name); err != nil {
			return nil, err
		}
		identities[source] = identity
	}
	return identities, rows.Err()
}

func (s *Server) resolveBusinessCatalogIDs(ctx context.Context, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `SELECT rule.public_id,rule.upstream_id FROM business_catalog_identities rule
 WHERE rule.public_id=ANY($1::text[]) AND (`+effectiveCatalogAlias+`) IS NOT NULL`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]string{}
	for rows.Next() {
		var publicID, upstreamID string
		if err := rows.Scan(&publicID, &upstreamID); err != nil {
			return nil, err
		}
		result[publicID] = upstreamID
	}
	return result, rows.Err()
}

func (s *Server) rewriteBusinessRequestModels(ctx context.Context, data map[string]any, batch bool) (bool, error) {
	objects := []map[string]any{data}
	if batch {
		requests, _ := data["requests"].([]any)
		for _, request := range requests {
			entry, _ := request.(map[string]any)
			if body, ok := entry["body"].(map[string]any); ok {
				objects = append(objects, body)
			}
		}
	}
	var ids []string
	for _, obj := range objects {
		if id, _ := obj["model"].(string); id != "" {
			ids = append(ids, id)
		}
		models, _ := obj["models"].([]any)
		for _, value := range models {
			if id, _ := value.(string); id != "" {
				ids = append(ids, id)
			}
		}
	}
	slices.Sort(ids)
	aliases, err := s.resolveBusinessCatalogIDs(ctx, slices.Compact(ids))
	if err != nil || len(aliases) == 0 {
		return false, err
	}
	for _, obj := range objects {
		if id, _ := obj["model"].(string); aliases[id] != "" {
			obj["model"] = aliases[id]
		}
		models, _ := obj["models"].([]any)
		for i, value := range models {
			if id, _ := value.(string); aliases[id] != "" {
				models[i] = aliases[id]
			}
		}
	}
	return true, nil
}

func businessPublicCatalogItem(item json.RawMessage, identities map[string]catalogIdentity) (string, json.RawMessage) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(item, &obj) != nil {
		return "", item
	}
	var id string
	_ = json.Unmarshal(obj["id"], &id)
	override := identities[id]
	if override.ID == "" && override.Name == "" {
		return id, item
	}
	if override.ID != "" {
		obj["upstream_id"] = obj["id"]
		obj["id"] = encodeBusinessJSON(override.ID)
	}
	if override.Name != "" {
		obj["name"] = encodeBusinessJSON(override.Name)
	}
	return valueOr(override.ID, id), encodeBusinessJSON(obj)
}

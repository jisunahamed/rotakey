package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Server) businessCatalogWebhook(w http.ResponseWriter, r *http.Request, b businessProfile) {
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		var endpoint, revision string
		var delivered *time.Time
		var status *int
		err := s.db.QueryRow(ctx, `SELECT destination,delivered_revision,last_status,delivered_at FROM business_catalog_webhooks WHERE business_id=$1`, b.ID).
			Scan(&endpoint, &revision, &status, &delivered)
		if errors.Is(err, pgx.ErrNoRows) {
			writeJSON(w, 200, map[string]any{"enabled": false})
		} else if err != nil {
			businessDBError(w)
		} else {
			writeJSON(w, 200, map[string]any{"enabled": true, "url": endpoint, "delivered_revision": revision, "last_status": status, "delivered_at": delivered})
		}
	case http.MethodPut:
		var input struct {
			URL    string `json:"url"`
			Secret string `json:"secret"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&input) != nil || len(input.Secret) < 32 || len(input.Secret) > 1024 {
			writeError(w, 400, "invalid_webhook", "Supply an HTTPS url and a signing secret of at least 32 bytes.")
			return
		}
		endpoint, err := validateProviderURL(input.URL, false)
		if err != nil {
			writeError(w, 400, "invalid_webhook_url", err.Error())
			return
		}
		cipher, err := s.vault.Encrypt([]byte(input.Secret))
		id, idErr := newID("hook")
		if err != nil || idErr != nil {
			businessDBError(w)
			return
		}
		_, err = s.db.Exec(ctx, `INSERT INTO business_catalog_webhooks(business_id,config_id,destination,secret_cipher)
 VALUES($1,$2,$3,$4) ON CONFLICT (business_id) DO UPDATE SET config_id=EXCLUDED.config_id,destination=EXCLUDED.destination,
 secret_cipher=EXCLUDED.secret_cipher,delivered_revision='',last_status=NULL,delivered_at=NULL,next_attempt_at=NOW()`, b.ID, id, endpoint.String(), cipher)
		if err != nil {
			businessDBError(w)
			return
		}
		writeJSON(w, 200, map[string]any{"enabled": true, "url": endpoint.String()})
	case http.MethodDelete:
		if _, err := s.db.Exec(ctx, `DELETE FROM business_catalog_webhooks WHERE business_id=$1`, b.ID); err != nil {
			businessDBError(w)
			return
		}
		w.WriteHeader(204)
	default:
		businessNotFound(w)
	}
}

type catalogWebhookDelivery struct {
	business, id, destination string
	secret                    []byte
}

func (s *Server) partnerCatalogWebhookLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		s.deliverCatalogWebhooks(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) deliverCatalogWebhooks(ctx context.Context) {
	catalog, err := s.loadPartnerCatalog(ctx)
	if err != nil || catalog.Revision == "" || catalog.SchemaVersion != partnerCatalogSchema {
		return
	}
	rows, err := s.db.Query(ctx, `SELECT business_id,config_id,destination,secret_cipher FROM business_catalog_webhooks
 WHERE delivered_revision<>$1 AND next_attempt_at<=NOW() ORDER BY next_attempt_at LIMIT 20`, catalog.Revision)
	if err != nil {
		return
	}
	var pending []catalogWebhookDelivery
	for rows.Next() {
		var delivery catalogWebhookDelivery
		if rows.Scan(&delivery.business, &delivery.id, &delivery.destination, &delivery.secret) == nil {
			pending = append(pending, delivery)
		}
	}
	rows.Close()
	for _, delivery := range pending {
		claimed, err := s.db.Exec(ctx, `UPDATE business_catalog_webhooks SET next_attempt_at=NOW()+INTERVAL '2 minutes'
 WHERE config_id=$1 AND delivered_revision<>$2 AND next_attempt_at<=NOW()`, delivery.id, catalog.Revision)
		if err != nil || claimed.RowsAffected() != 1 {
			continue
		}
		status := s.sendCatalogWebhook(ctx, delivery, catalog)
		if status/100 == 2 {
			_, _ = s.db.Exec(ctx, `UPDATE business_catalog_webhooks SET last_status=$2,delivered_revision=$3,delivered_at=NOW() WHERE config_id=$1`,
				delivery.id, status, catalog.Revision)
		} else {
			_, _ = s.db.Exec(ctx, `UPDATE business_catalog_webhooks SET last_status=NULLIF($2,0),next_attempt_at=NOW()+INTERVAL '5 minutes' WHERE config_id=$1`, delivery.id, status)
		}
	}
}

func (s *Server) sendCatalogWebhook(ctx context.Context, delivery catalogWebhookDelivery, catalog partnerCatalog) int {
	secret, err := s.vault.Decrypt(delivery.secret)
	if err != nil {
		return 0
	}
	body := encodeBusinessJSON(map[string]any{
		"type": "catalog.updated", "event_id": delivery.business + ":" + catalog.Revision,
		"business_id": delivery.business, "revision": catalog.Revision, "previous_revision": catalog.PreviousRevision,
		"model_count": len(catalog.Data), "checked_at": catalog.CheckedAt, "changed_at": catalog.ChangedAt,
		"catalog_path": "/v1/catalog/models", "changes": catalog.Changes,
	})
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signature := hmac.New(sha256.New, secret)
	_, _ = signature.Write([]byte(timestamp + "."))
	_, _ = signature.Write(body)
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, delivery.destination, bytes.NewReader(body))
	if err != nil {
		return 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Rotakey-Timestamp", timestamp)
	req.Header.Set("X-Rotakey-Signature", "sha256="+hex.EncodeToString(signature.Sum(nil)))
	res, err := s.businessHTTPClient().Do(req)
	if err != nil {
		return 0
	}
	_ = res.Body.Close()
	return res.StatusCode
}

package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Server) adminBusinessCatalogWebhook(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx := r.Context()
	var exists bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM businesses WHERE id=$1)", id).Scan(&exists); err != nil {
		businessDBError(w)
		return
	}
	if !exists {
		businessNotFound(w)
		return
	}
	if r.Method == http.MethodGet {
		s.businessCatalogWebhook(w, r, businessProfile{ID: id})
		return
	}
	var in struct {
		URL    string `json:"url"`
		Secret string `json:"secret"`
	}
	if err := decodeJSON(w, r, 16<<10, &in); err != nil {
		return
	}
	endpoint, err := validateProviderURL(in.URL, false)
	if err != nil {
		writeError(w, 400, "invalid_webhook_url", err.Error())
		return
	}
	var previousID, previousURL string
	var cipher []byte
	err = s.db.QueryRow(ctx, "SELECT config_id,destination,secret_cipher FROM business_catalog_webhooks WHERE business_id=$1", id).
		Scan(&previousID, &previousURL, &cipher)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		businessDBError(w)
		return
	}
	if in.Secret == "" {
		previous, _ := url.Parse(previousURL)
		if len(cipher) == 0 || previous == nil || !strings.EqualFold(previous.Host, endpoint.Host) {
			writeError(w, 400, "webhook_secret_required", "Enter the signing secret configured on the receiver.")
			return
		}
	} else {
		if len(in.Secret) < 32 || len(in.Secret) > 1024 {
			writeError(w, 400, "invalid_webhook_secret", "The signing secret must be 32 to 1024 bytes.")
			return
		}
		cipher, err = s.vault.Encrypt([]byte(in.Secret))
		if err != nil {
			businessDBError(w)
			return
		}
	}
	catalog, err := s.readPartnerCatalog(ctx, true)
	if err != nil || catalog.Revision == "" || catalog.SchemaVersion != partnerCatalogSchema {
		writeError(w, 503, "catalog_unavailable", "Wait for the current model catalog to sync, then try again.")
		return
	}
	configID, err := newID("hook")
	if err != nil {
		businessDBError(w)
		return
	}
	status, acknowledged := s.sendCatalogWebhook(ctx, catalogWebhookDelivery{business: id, destination: endpoint.String(), secret: cipher}, catalog, true)
	if status/100 != 2 {
		s.logBusinessCatalog(ctx, id, "business.catalog_webhook.verification_failed", catalog, status)
		message := "The receiver could not be reached to verify the webhook."
		if status != 0 {
			message = fmt.Sprintf("The receiver returned HTTP %d. Check the callback URL and the receiver's signing secret.", status)
		}
		writeError(w, 422, "webhook_verification_failed", message)
		return
	}
	if !acknowledged {
		s.logBusinessCatalog(ctx, id, "business.catalog_webhook.unacknowledged", catalog, status)
		writeError(w, 422, "webhook_acknowledgement_missing", "The receiver did not acknowledge the signed catalog event.")
		return
	}
	var deliveredAt time.Time
	err = s.db.QueryRow(ctx, `INSERT INTO business_catalog_webhooks AS existing
 (business_id,config_id,destination,secret_cipher,delivered_revision,last_status,delivered_at)
 SELECT $1,$2,$3,$4,$5,$6,NOW() WHERE $7='' OR EXISTS (
   SELECT 1 FROM business_catalog_webhooks WHERE business_id=$1 AND config_id=$7
 )
 ON CONFLICT (business_id) DO UPDATE SET config_id=EXCLUDED.config_id,destination=EXCLUDED.destination,
 secret_cipher=EXCLUDED.secret_cipher,delivered_revision=EXCLUDED.delivered_revision,last_status=EXCLUDED.last_status,
 delivered_at=EXCLUDED.delivered_at,next_attempt_at=NOW() WHERE existing.config_id=$7
 RETURNING delivered_at`, id, configID, endpoint.String(), cipher, catalog.Revision, status, previousID).Scan(&deliveredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 409, "webhook_changed", "The webhook changed during verification. Refresh and try again.")
		return
	}
	if err != nil {
		businessDBError(w)
		return
	}
	s.logBusinessCatalog(ctx, id, "business.catalog_webhook.verified", catalog, status)
	writeJSON(w, 200, map[string]any{"enabled": true, "url": endpoint.String(), "delivered_revision": catalog.Revision, "last_status": status, "delivered_at": deliveredAt})
}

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
		s.logBusiness(ctx, b.ID, "business.catalog_webhook.registered", "", 200)
		writeJSON(w, 200, map[string]any{"enabled": true, "url": endpoint.String()})
	case http.MethodDelete:
		if _, err := s.db.Exec(ctx, `DELETE FROM business_catalog_webhooks WHERE business_id=$1`, b.ID); err != nil {
			businessDBError(w)
			return
		}
		s.logBusiness(ctx, b.ID, "business.catalog_webhook.removed", "", 204)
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
	catalog, err := s.readPartnerCatalog(ctx, true)
	if err != nil || catalog.Revision == "" || catalog.SchemaVersion != partnerCatalogSchema {
		return
	}
	if catalog.CheckedAt != nil && (catalog.DetailsCheckedAt == nil || catalog.DetailsCheckedAt.Before(*catalog.CheckedAt)) {
		return
	}
	rows, err := s.db.Query(ctx, `SELECT business_id,config_id,destination,secret_cipher FROM business_catalog_webhooks
 WHERE (delivered_revision<>$1 OR delivered_at<$2::timestamptz) AND next_attempt_at<=NOW()
 ORDER BY next_attempt_at LIMIT 20`, catalog.Revision, catalog.DetailsCheckedAt)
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
 WHERE config_id=$1 AND (delivered_revision<>$2 OR delivered_at<$3::timestamptz) AND next_attempt_at<=NOW()`, delivery.id, catalog.Revision, catalog.DetailsCheckedAt)
		if err != nil || claimed.RowsAffected() != 1 {
			continue
		}
		status, accepted := s.sendCatalogWebhook(ctx, delivery, catalog, false)
		if accepted {
			s.logBusinessCatalog(ctx, delivery.business, "business.catalog_webhook.delivered", catalog, status)
			_, _ = s.db.Exec(ctx, `UPDATE business_catalog_webhooks SET last_status=$2,delivered_revision=$3,delivered_at=NOW() WHERE config_id=$1`,
				delivery.id, status, catalog.Revision)
		} else {
			action := "business.catalog_webhook.failed"
			if status/100 == 2 {
				action = "business.catalog_webhook.unacknowledged"
			}
			s.logBusinessCatalog(ctx, delivery.business, action, catalog, status)
			_, _ = s.db.Exec(ctx, `UPDATE business_catalog_webhooks SET last_status=NULLIF($2,0),next_attempt_at=NOW()+INTERVAL '5 minutes' WHERE config_id=$1`, delivery.id, status)
		}
	}
}

func (s *Server) sendCatalogWebhook(ctx context.Context, delivery catalogWebhookDelivery, catalog partnerCatalog, verify bool) (int, bool) {
	eventID := catalogWebhookEventID(delivery.business, catalog)
	body := encodeBusinessJSON(map[string]any{
		"type": "catalog.updated", "event_id": eventID,
		"business_id": delivery.business, "revision": catalog.Revision, "previous_revision": catalog.PreviousRevision,
		"model_count": catalog.ModelCount, "checked_at": catalog.CheckedAt, "changed_at": catalog.ChangedAt,
		"details_checked_at": catalog.DetailsCheckedAt,
		"catalog_path":       "/v1/catalog/models", "changes": catalog.Changes,
	})
	return s.sendSignedCatalogEvent(ctx, delivery, eventID, body, verify)
}

func (s *Server) sendSignedCatalogEvent(ctx context.Context, delivery catalogWebhookDelivery, eventID string, body []byte, verify bool) (int, bool) {
	secret, err := s.vault.Decrypt(delivery.secret)
	if err != nil {
		return 0, false
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signature := hmac.New(sha256.New, secret)
	_, _ = signature.Write([]byte(timestamp + "."))
	_, _ = signature.Write(body)
	timeout := 25 * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, delivery.destination, bytes.NewReader(body))
	if err != nil {
		return 0, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Rotakey-Timestamp", timestamp)
	req.Header.Set("X-Rotakey-Signature", "sha256="+hex.EncodeToString(signature.Sum(nil)))
	res, err := s.businessHTTPClient().Do(req)
	if err != nil {
		return 0, false
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return res.StatusCode, false
	}
	raw, truncated, err := boundedBody(res.Body, 64<<10)
	var ack struct {
		OK         bool   `json:"ok"`
		EventID    string `json:"eventId"`
		SyncResult struct {
			Error string `json:"error"`
		} `json:"syncResult"`
	}
	decoded := err == nil && !truncated && json.Unmarshal(raw, &ack) == nil
	if ack.SyncResult.Error != "" {
		return res.StatusCode, false
	}
	return res.StatusCode, !verify || (decoded && ack.OK && ack.EventID == eventID)
}

func catalogWebhookEventID(businessID string, catalog partnerCatalog) string {
	id := businessID + ":" + catalog.Revision
	if catalog.DetailsCheckedAt != nil {
		id += ":" + strconv.FormatInt(catalog.DetailsCheckedAt.UnixNano(), 10)
	}
	return id
}

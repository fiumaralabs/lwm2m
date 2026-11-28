package sqlite

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/fiumaralabs/lwm2m/store"
)

// WebhookDeliveries shares the lifetime of the owning Devices database.
type WebhookDeliveries struct{ db *sql.DB }

var _ store.WebhookDeliveries = (*WebhookDeliveries)(nil)

func (s *Devices) WebhookDeliveries() *WebhookDeliveries { return &WebhookDeliveries{db: s.db} }

type deliveryEnvelope struct {
	Delivery store.WebhookDelivery
	Envelope []byte
}

func (s *WebhookDeliveries) Append(tenant, webhook string, d store.WebhookDelivery) {
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	// Write first so SQLite obtains the writer lock before reading the webhook.
	// A deferred read-to-write upgrade can fail immediately under contention.
	err = tx.QueryRow(`INSERT INTO webhook_delivery_counts (tenant,webhook,event,attempt)
 SELECT ?,?,?,1 WHERE EXISTS (SELECT 1 FROM webhooks WHERE tenant=? AND id=?)
 ON CONFLICT(tenant,webhook,event) DO UPDATE SET attempt=attempt+1 RETURNING attempt`, tenant, webhook, d.EventID, tenant, webhook).Scan(&d.Attempt)
	if err != nil {
		return
	}
	body, err := json.Marshal(deliveryEnvelope{Delivery: d, Envelope: d.Envelope})
	if err != nil {
		return
	}
	if _, err = tx.Exec("INSERT INTO webhook_deliveries (tenant,webhook,id,body) VALUES (?,?,?,?)", tenant, webhook, d.ID, body); err != nil {
		return
	}
	if _, err = tx.Exec(`DELETE FROM webhook_deliveries WHERE tenant=? AND webhook=? AND seq NOT IN
 (SELECT seq FROM webhook_deliveries WHERE tenant=? AND webhook=? ORDER BY seq DESC LIMIT 1000)`, tenant, webhook, tenant, webhook); err != nil {
		return
	}
	_ = tx.Commit()
}

func decodeDelivery(body []byte) (store.WebhookDelivery, error) {
	var e deliveryEnvelope
	if err := json.Unmarshal(body, &e); err != nil {
		return store.WebhookDelivery{}, err
	}
	e.Delivery.Envelope = e.Envelope
	return e.Delivery, nil
}
func (s *WebhookDeliveries) Get(tenant, webhook, id string) (store.WebhookDelivery, error) {
	var body []byte
	err := s.db.QueryRow("SELECT body FROM webhook_deliveries WHERE tenant=? AND webhook=? AND id=? ORDER BY seq LIMIT 1", tenant, webhook, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return store.WebhookDelivery{}, store.ErrWebhookDeliveryNotFound
	}
	if err != nil {
		return store.WebhookDelivery{}, err
	}
	return decodeDelivery(body)
}
func (s *WebhookDeliveries) List(tenant, webhook, cursor string, limit int) ([]store.WebhookDelivery, string, error) {
	if limit < 1 {
		return nil, "", store.ErrWebhookCursor
	}
	var before int64
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		var v [3]string
		if err != nil || json.Unmarshal(raw, &v) != nil || v[0] != tenant || v[1] != webhook || v[2] == "" {
			return nil, "", store.ErrWebhookCursor
		}
		err = s.db.QueryRow("SELECT seq FROM webhook_deliveries WHERE tenant=? AND webhook=? AND id=? ORDER BY seq DESC LIMIT 1", tenant, webhook, v[2]).Scan(&before)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", store.ErrWebhookCursor
		}
		if err != nil {
			return nil, "", err
		}
	}
	rows, err := s.db.Query(`SELECT body FROM webhook_deliveries WHERE tenant=? AND webhook=? AND (?=0 OR seq<?) ORDER BY seq DESC LIMIT ?`, tenant, webhook, before, before, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := make([]store.WebhookDelivery, 0)
	for rows.Next() {
		var body []byte
		if err = rows.Scan(&body); err != nil {
			return nil, "", err
		}
		d, e := decodeDelivery(body)
		if e != nil {
			return nil, "", e
		}
		items = append(items, d)
	}
	if err = rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		raw, _ := json.Marshal([3]string{tenant, webhook, items[len(items)-1].ID})
		next = base64.RawURLEncoding.EncodeToString(raw)
	}
	return items, next, nil
}

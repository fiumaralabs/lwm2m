package sqlite

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/id"
	"github.com/fiumaralabs/lwm2m/store"
)

// Events shares its owning Devices store's connection and lifetime.
// Configure Clock and Retention before use; defaults are UTC now and seven days.
type Events struct {
	db        *sql.DB
	Clock     func() time.Time
	Retention time.Duration
}

var _ store.Events = (*Events)(nil)

//go:embed 041_event_receipt_key.sql
var eventReceiptKeyMigration string

// Reserved schema versions keep user_version at 23, so detect the column.
func migrateEventReceiptKey(tx *sql.Tx) error {
	rows, err := tx.Query("PRAGMA table_info(events)")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		found = found || name == "receipt_key"
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !found {
		_, err = tx.Exec(eventReceiptKeyMigration)
	}
	return err
}

func (s *Devices) Events() *Events { return &Events{db: s.db} }

func (s *Events) now() time.Time {
	if s.Clock != nil {
		return s.Clock().UTC()
	}
	return time.Now().UTC()
}

func (s *Events) trim(tx *sql.Tx, tenant string, now time.Time) error {
	retention := s.Retention
	if retention <= 0 {
		v, err := readSettings(tx, tenant)
		if err != nil {
			return err
		}
		const day = 24 * time.Hour
		if v.Events.RetentionDays > int64((1<<63-1)/day) {
			retention = 1<<63 - 1
		} else {
			retention = time.Duration(v.Events.RetentionDays) * day
		}
	}
	cutoffTime := now.Add(-retention)
	cutoff := int64(-1 << 63)
	if cutoffTime.After(time.Unix(0, cutoff)) {
		cutoff = cutoffTime.UnixNano()
	}
	if _, err := tx.Exec(`UPDATE event_heads SET low=max(low,coalesce((SELECT max(sequence) FROM events WHERE tenant=? AND stamp<?),0)) WHERE tenant=?`, tenant, cutoff, tenant); err != nil {
		return err
	}
	_, err := tx.Exec("DELETE FROM events WHERE tenant=? AND stamp<?", tenant, cutoff)
	return err
}

func (s *Events) Append(tenant, kind, device string, data json.RawMessage) (store.Event, error) {
	e := store.Event{SpecVersion: "1.0", ID: id.New("evt"), Source: "/tenants/" + tenant, Type: kind, Time: s.now(), Subject: device, DataContentType: "application/json", Data: append(json.RawMessage(nil), data...)}
	tx, err := s.db.Begin()
	if err != nil {
		return store.Event{}, err
	}
	defer tx.Rollback()
	var sequence int64
	err = tx.QueryRow(`INSERT INTO event_heads(tenant,sequence) VALUES(?,1) ON CONFLICT(tenant) DO UPDATE SET sequence=sequence+1 RETURNING sequence`, tenant).Scan(&sequence)
	if err != nil {
		return store.Event{}, err
	}
	e.Sequence = fmt.Sprintf("%018d", sequence)
	envelope := e
	envelope.Data = nil // Keep the original payload bytes, including nil, in the BLOB.
	body, err := json.Marshal(envelope)
	if err != nil {
		return store.Event{}, err
	}
	if err := s.trim(tx, tenant, e.Time); err != nil {
		return store.Event{}, err
	}
	if _, err := tx.Exec("INSERT INTO events(tenant,sequence,type,device,stamp,body,data) VALUES(?,?,?,?,?,?,?)", tenant, sequence, kind, device, e.Time.UnixNano(), string(body), []byte(e.Data)); err != nil {
		return store.Event{}, err
	}
	if err := tx.Commit(); err != nil {
		return store.Event{}, err
	}
	return e, nil
}

// AppendKeyed appends at most one retained event per tenant and receipt key.
func (s *Events) AppendKeyed(tenant, kind, device, receiptKey string, data json.RawMessage) (store.Event, bool, error) {
	if receiptKey == "" {
		e, err := s.Append(tenant, kind, device, data)
		return e, err == nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return store.Event{}, false, err
	}
	defer tx.Rollback()
	now := s.now()
	if err := s.trim(tx, tenant, now); err != nil {
		return store.Event{}, false, err
	}
	var body string
	var payload []byte
	err = tx.QueryRow("SELECT body,data FROM events WHERE tenant=? AND receipt_key=?", tenant, receiptKey).Scan(&body, &payload)
	if err == nil {
		var e store.Event
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			return store.Event{}, false, err
		}
		e.Data = payload
		if err := tx.Commit(); err != nil {
			return store.Event{}, false, err
		}
		return e, false, nil
	}
	if err != sql.ErrNoRows {
		return store.Event{}, false, err
	}
	e := store.Event{SpecVersion: "1.0", ID: id.New("evt"), Source: "/tenants/" + tenant, Type: kind, Time: now, Subject: device, DataContentType: "application/json", Data: append(json.RawMessage(nil), data...)}
	var sequence int64
	if err := tx.QueryRow(`INSERT INTO event_heads(tenant,sequence) VALUES(?,1) ON CONFLICT(tenant) DO UPDATE SET sequence=sequence+1 RETURNING sequence`, tenant).Scan(&sequence); err != nil {
		return store.Event{}, false, err
	}
	e.Sequence = fmt.Sprintf("%018d", sequence)
	envelope := e
	envelope.Data = nil
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return store.Event{}, false, err
	}
	result, err := tx.Exec("INSERT INTO events(tenant,sequence,type,device,stamp,body,data,receipt_key) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(tenant,receipt_key) WHERE receipt_key IS NOT NULL DO NOTHING", tenant, sequence, kind, device, now.UnixNano(), string(encoded), []byte(e.Data), receiptKey)
	if err != nil {
		return store.Event{}, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return store.Event{}, false, err
	}
	if inserted == 0 {
		// Roll back the head increment; fetch the winning row in a new transaction.
		if err := tx.Rollback(); err != nil {
			return store.Event{}, false, err
		}
		return s.AppendKeyed(tenant, kind, device, receiptKey, data)
	}
	if err := tx.Commit(); err != nil {
		return store.Event{}, false, err
	}
	return e, true, nil
}

func (s *Events) List(tenant string, f store.EventFilter) ([]store.Event, bool, error) {
	if f.Limit < 1 || f.After != "" && !store.ValidSequence(f.After) || f.Before != "" && !store.ValidSequence(f.Before) {
		return nil, false, store.ErrEventQuery
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := s.trim(tx, tenant, s.now()); err != nil {
		return nil, false, err
	}
	var low int64
	if err := tx.QueryRow("SELECT coalesce((SELECT low FROM event_heads WHERE tenant=?),0)", tenant).Scan(&low); err != nil {
		return nil, false, err
	}
	query, args := "SELECT body,data FROM events WHERE tenant=?", []any{tenant}
	for _, bound := range []struct{ value, clause string }{{f.After, " AND sequence>CAST(? AS INTEGER)"}, {f.Before, " AND sequence<CAST(? AS INTEGER)"}, {f.Device, " AND device=?"}} {
		if bound.value != "" {
			query += bound.clause
			args = append(args, bound.value)
		}
	}
	if f.Type != "" {
		var clauses []string
		for _, pattern := range strings.Split(f.Type, ",") {
			if strings.HasSuffix(pattern, "*") {
				prefix := strings.TrimSuffix(pattern, "*")
				clauses = append(clauses, "substr(type,1,length(?))=?")
				args = append(args, prefix, prefix)
			} else {
				clauses = append(clauses, "type=?")
				args = append(args, pattern)
			}
		}
		query += " AND (" + strings.Join(clauses, " OR ") + ")"
	}
	query += " ORDER BY sequence"
	if f.Newest {
		query += " DESC"
	}
	query += " LIMIT ?"
	args = append(args, f.Limit)
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := make([]store.Event, 0)
	for rows.Next() {
		var body string
		var data []byte
		var e store.Event
		if err := rows.Scan(&body, &data); err != nil {
			return nil, false, err
		}
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			return nil, false, err
		}
		e.Data = data
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if err := rows.Close(); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return out, f.After != "" && f.After < fmt.Sprintf("%018d", low), nil
}

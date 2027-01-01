package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/id"
	"github.com/fiumaralabs/lwm2m/store"
)

// Events shares the DB pool. Configure Clock and Retention before use.
type Events struct {
	db        *pool
	Clock     func() time.Time
	Retention time.Duration
}

var _ store.Events = (*Events)(nil)

func (s *Events) now() time.Time {
	if s.Clock != nil {
		return s.Clock().UTC()
	}
	return time.Now().UTC()
}

// lockTenant serializes appends, retention and replay snapshots for a tenant.
func lockTenant(tx *poolTx, tenant string) error {
	_, err := tx.Exec(`INSERT INTO event_heads(tenant) VALUES($1) ON CONFLICT(tenant) DO UPDATE SET tenant=EXCLUDED.tenant`, tenant)
	return err
}

func (s *Events) trim(tx *poolTx, tenant string, now time.Time) error {
	retention := s.Retention
	if retention <= 0 {
		var body []byte
		err := tx.QueryRow("SELECT body FROM settings WHERE tenant=$1", tenant).Scan(&body)
		v := store.DefaultSettings()
		if err == nil {
			v, err = decode(body)
		} else if err == sql.ErrNoRows {
			err = nil
		}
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
	if _, err := tx.Exec(`UPDATE event_heads SET low=greatest(low,coalesce((SELECT max(sequence) FROM events WHERE tenant=$1 AND stamp<$2),0)) WHERE tenant=$1`, tenant, cutoff); err != nil {
		return err
	}
	_, err := deleteInBatches(context.Background(), tx, "DELETE FROM events WHERE ctid = ANY(ARRAY(SELECT ctid FROM events WHERE tenant=$1 AND stamp<$2 LIMIT $3))", tenant, cutoff)
	return err
}

func scanEvent(row interface{ Scan(...any) error }) (store.Event, error) {
	var body string
	var data []byte
	var event store.Event
	if err := row.Scan(&body, &data); err != nil {
		return event, err
	}
	if err := json.Unmarshal([]byte(body), &event); err != nil {
		return event, err
	}
	event.Data = data
	return event, nil
}

func (s *Events) Append(tenant, kind, device string, data json.RawMessage) (store.Event, error) {
	event, _, err := s.AppendKeyed(tenant, kind, device, "", data)
	return event, err
}

// AppendKeyed appends at most one retained event per tenant and receipt key.
func (s *Events) AppendKeyed(tenant, kind, device, receiptKey string, data json.RawMessage) (store.Event, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return store.Event{}, false, err
	}
	defer tx.Rollback()
	if err := lockTenant(tx, tenant); err != nil {
		return store.Event{}, false, err
	}
	now := s.now()
	if err := s.trim(tx, tenant, now); err != nil {
		return store.Event{}, false, err
	}
	if receiptKey != "" {
		event, err := scanEvent(tx.QueryRow("SELECT body,data FROM events WHERE tenant=$1 AND receipt_key=$2", tenant, receiptKey))
		if err == nil {
			if err = tx.Commit(); err != nil {
				return store.Event{}, false, err
			}
			return event, false, nil
		}
		if err != sql.ErrNoRows {
			return store.Event{}, false, err
		}
	}
	event := store.Event{SpecVersion: "1.0", ID: id.New("evt"), Source: "/tenants/" + tenant, Type: kind, Time: now, Subject: device, DataContentType: "application/json", Data: append(json.RawMessage(nil), data...)}
	var sequence int64
	if err := tx.QueryRow("UPDATE event_heads SET sequence=sequence+1 WHERE tenant=$1 RETURNING sequence", tenant).Scan(&sequence); err != nil {
		return store.Event{}, false, err
	}
	event.Sequence = fmt.Sprintf("%018d", sequence)
	envelope := event
	envelope.Data = nil
	body, err := json.Marshal(envelope)
	if err != nil {
		return store.Event{}, false, err
	}
	var key any
	if receiptKey != "" {
		key = receiptKey
	}
	_, err = tx.Exec("INSERT INTO events(tenant,sequence,type,device,stamp,body,data,receipt_key) VALUES($1,$2,$3,$4,$5,$6,$7,$8)", tenant, sequence, kind, device, now.UnixNano(), string(body), []byte(event.Data), key)
	if err != nil {
		return store.Event{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return store.Event{}, false, err
	}
	return event, true, nil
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
	if err := lockTenant(tx, tenant); err != nil {
		return nil, false, err
	}
	if err := s.trim(tx, tenant, s.now()); err != nil {
		return nil, false, err
	}
	var low int64
	if err := tx.QueryRow("SELECT low FROM event_heads WHERE tenant=$1", tenant).Scan(&low); err != nil {
		return nil, false, err
	}
	query := "SELECT body,data FROM events WHERE tenant=$1"
	args := []any{tenant}
	add := func(clause string, value any) { args = append(args, value); query += fmt.Sprintf(clause, len(args)) }
	if f.After != "" {
		add(" AND sequence>CAST($%d AS BIGINT)", f.After)
	}
	if f.Before != "" {
		add(" AND sequence<CAST($%d AS BIGINT)", f.Before)
	}
	if f.Device != "" {
		add(" AND device=$%d", f.Device)
	}
	if f.Type != "" {
		var clauses []string
		for _, pattern := range strings.Split(f.Type, ",") {
			args = append(args, strings.TrimSuffix(pattern, "*"))
			n := len(args)
			if strings.HasSuffix(pattern, "*") {
				clauses = append(clauses, fmt.Sprintf("left(type,length($%d))=$%d", n, n))
			} else {
				clauses = append(clauses, fmt.Sprintf("type=$%d", n))
			}
		}
		query += " AND (" + strings.Join(clauses, " OR ") + ")"
	}
	query += " ORDER BY sequence"
	if f.Newest {
		query += " DESC"
	}
	add(" LIMIT $%d", f.Limit)
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, false, err
	}
	out := make([]store.Event, 0)
	for rows.Next() {
		event, err := scanEvent(rows)
		if err != nil {
			rows.Close()
			return nil, false, err
		}
		out = append(out, event)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return out, f.After != "" && f.After < fmt.Sprintf("%018d", low), nil
}

package postgres

import (
	"database/sql"
	"encoding/json"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

// Audit shares its owning Devices store's connection and lifetime.
type Audit struct{ db *sql.DB }

var _ apiv1.AuditStore = (*Audit)(nil)

// Audit returns an audit store using the shared connection pool.
func (d *Devices) Audit() *Audit { return &Audit{db: d.db} }

func (s *Audit) Append(tenant string, entry apiv1.AuditEntry) error {
	requestID := entry.RequestID
	entry.RequestID = ""
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("INSERT INTO audit_log(tenant,body,request_id) VALUES($1,$2,$3)", tenant, string(body), requestID)
	return err
}

func (s *Audit) List(tenant string) ([]apiv1.AuditEntry, error) {
	rows, err := s.db.Query("SELECT body,request_id FROM audit_log WHERE tenant=$1 ORDER BY sequence", tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []apiv1.AuditEntry
	for rows.Next() {
		var body, requestID string
		if err := rows.Scan(&body, &requestID); err != nil {
			return nil, err
		}
		var entry apiv1.AuditEntry
		if err := json.Unmarshal([]byte(body), &entry); err != nil {
			return nil, err
		}
		entry.RequestID = requestID
		out = append(out, entry)
	}
	return out, rows.Err()
}

package postgres

import (
	"encoding/json"
	"fmt"

	"github.com/fiumaralabs/lwm2m/store"
)

// AllWithError lists all credentials or returns an error without partial results.
func (s *OSCORECredentials) AllWithError() ([]store.OSCORECredentialRecord, error) {
	rows, err := s.db.Query(`SELECT tenant,endpoint,params,updated_at FROM oscore_credentials ORDER BY tenant,endpoint`)
	if err != nil {
		return nil, fmt.Errorf("list OSCORE credentials: %w", err)
	}
	defer rows.Close()
	out := make([]store.OSCORECredentialRecord, 0)
	for rows.Next() {
		var record store.OSCORECredentialRecord
		var data []byte
		if err := rows.Scan(&record.Tenant, &record.Endpoint, &data, &record.Credential.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan OSCORE credential: %w", err)
		}
		if err := json.Unmarshal(data, &record.Credential.Params); err != nil {
			return nil, fmt.Errorf("decode OSCORE credential: %w", err)
		}
		record.Credential.UpdatedAt = record.Credential.UpdatedAt.UTC()
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate OSCORE credentials: %w", err)
	}
	return out, nil
}

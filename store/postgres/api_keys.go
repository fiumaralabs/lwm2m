package postgres

import (
	"database/sql"
	"encoding/json"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

// APIKeys persists key hashes and metadata on the shared database.
type APIKeys struct{ db *sql.DB }

func (s *APIKeys) Get(id string) (store.APIKey, error) {
	var body []byte
	var key store.APIKey
	err := s.db.QueryRow("SELECT body FROM api_keys WHERE id=$1", id).Scan(&body)
	if err == sql.ErrNoRows {
		return key, store.ErrAPIKeyNotFound
	}
	if err == nil {
		err = json.Unmarshal(body, &key)
	}
	return key, err
}

func (s *APIKeys) Create(key store.APIKey) error {
	body, err := json.Marshal(key)
	if err != nil {
		return err
	}
	var id string
	err = s.db.QueryRow("INSERT INTO api_keys(id,tenant,body) VALUES($1,$2,$3) ON CONFLICT(id) DO NOTHING RETURNING id", key.ID, key.Tenant, string(body)).Scan(&id)
	if err == sql.ErrNoRows {
		return store.ErrAPIKeyExists
	}
	return err
}

func (s *APIKeys) List(tenant string) ([]store.KeyMetadata, error) {
	rows, err := s.db.Query("SELECT body FROM api_keys WHERE tenant=$1 ORDER BY id COLLATE \"C\"", tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]store.KeyMetadata, 0)
	for rows.Next() {
		var body []byte
		var key store.APIKey
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(body, &key); err != nil {
			return nil, err
		}
		out = append(out, key.KeyMetadata)
	}
	return out, rows.Err()
}

func keyMutation(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return store.ErrAPIKeyNotFound
	}
	return err
}

func (s *APIKeys) Delete(tenant, id string) error {
	return keyMutation(s.db.Exec("DELETE FROM api_keys WHERE tenant=$1 AND id=$2", tenant, id))
}

func (s *APIKeys) Touch(id string, at time.Time) error {
	stamp, err := at.MarshalText()
	if err != nil {
		return err
	}
	return keyMutation(s.db.Exec("UPDATE api_keys SET body=jsonb_set(body, '{lastUsedAt}', to_jsonb($2::text)) WHERE id=$1", id, string(stamp)))
}

var _ store.APIKeys = (*APIKeys)(nil)

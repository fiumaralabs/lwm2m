package postgres

import (
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/store"
)

// State shares its owning DB's connection pool.
type State struct{ db *sql.DB }

var _ store.State = (*State)(nil)

func (s *State) Record(o operations.Operation) error {
	if o.Status != operations.Succeeded || o.CompletedAt == nil {
		return nil
	}
	if o.Type != "read" && o.Type != "write" && o.Type != "delete" && o.Type != "notification" && o.Type != "send" {
		return nil
	}
	if o.Type == "delete" {
		var q struct{ Path string }
		if err := json.Unmarshal(o.Request, &q); err != nil {
			return err
		}
		_, err := s.db.Exec(`DELETE FROM state_values WHERE tenant=$1 AND device=$2 AND prefix=$3 AND ($4='/' OR path=$4 OR left(path, length($4)+1)=$4||'/')`, o.Tenant, o.Device, o.Prefix, q.Path)
		return err
	}
	var result struct {
		Values []store.StateValue `json:"values"`
	}
	if err := json.Unmarshal(o.Result, &result); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, v := range result.Values {
		if v.Type == "" || len(v.Value) == 0 {
			continue
		}
		if v.Prefix == "" {
			v.Prefix = o.Prefix
		}
		v.Source, v.ReceivedAt = o.Type, *o.CompletedAt
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO state_values(tenant,device,prefix,path,payload) VALUES($1,$2,$3,$4,$5) ON CONFLICT(tenant,device,prefix,path) DO UPDATE SET payload=excluded.payload`, o.Tenant, o.Device, v.Prefix, v.Path, string(data)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *State) List(tenant, device, prefix string, paths []string) ([]store.StateValue, error) {
	rows, err := s.db.Query(`SELECT payload FROM state_values WHERE tenant=$1 AND device=$2 AND prefix=$3 ORDER BY path COLLATE "C"`, tenant, device, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []store.StateValue{}
	for rows.Next() {
		var data string
		var v store.StateValue
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &v); err != nil {
			return nil, err
		}
		match := len(paths) == 0
		for _, p := range paths {
			match = match || p == "/" || v.Path == p || strings.HasPrefix(v.Path, p+"/")
		}
		if match {
			values = append(values, v)
		}
	}
	return values, rows.Err()
}

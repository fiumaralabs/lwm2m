package postgres

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

// Tenants shares the DB connection pool. Database failures panic because
// apiv1.TenantStore has no error return.
type Tenants struct{ db *sql.DB }

var _ apiv1.TenantStore = (*Tenants)(nil)

func tenantDecode(payload []byte) apiv1.Tenant {
	var t apiv1.Tenant
	if err := json.Unmarshal(payload, &t); err != nil {
		panic(fmt.Errorf("tenants decode: %w", err))
	}
	return t
}
func tenantEncode(t apiv1.Tenant) []byte {
	b, err := json.Marshal(t)
	if err != nil {
		panic(fmt.Errorf("tenants encode: %w", err))
	}
	return b
}
func (s *Tenants) Get(id string) (apiv1.Tenant, bool) {
	var payload []byte
	err := s.db.QueryRow("SELECT payload FROM tenants WHERE store_key=$1", id).Scan(&payload)
	if err == sql.ErrNoRows {
		return apiv1.Tenant{}, false
	}
	if err != nil {
		panic(fmt.Errorf("tenants get: %w", err))
	}
	return tenantDecode(payload), true
}
func (s *Tenants) List() []apiv1.Tenant {
	rows, err := s.db.Query("SELECT payload FROM tenants")
	if err != nil {
		panic(fmt.Errorf("tenants list: %w", err))
	}
	defer rows.Close()
	result := make([]apiv1.Tenant, 0)
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			panic(fmt.Errorf("tenants scan: %w", err))
		}
		result = append(result, tenantDecode(payload))
	}
	if err := rows.Err(); err != nil {
		panic(fmt.Errorf("tenants list: %w", err))
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}
func (s *Tenants) Create(t apiv1.Tenant) bool {
	r, err := s.db.Exec("INSERT INTO tenants(store_key,payload) VALUES($1,$2) ON CONFLICT(store_key) DO NOTHING", t.ID, tenantEncode(t))
	if err != nil {
		panic(fmt.Errorf("tenants create: %w", err))
	}
	n, err := r.RowsAffected()
	if err != nil {
		panic(fmt.Errorf("tenants create: %w", err))
	}
	return n != 0
}
func (s *Tenants) Update(id string, f func(*apiv1.Tenant) bool) (apiv1.Tenant, bool, bool) {
	tx, err := s.db.Begin()
	if err != nil {
		panic(fmt.Errorf("tenants update: %w", err))
	}
	defer tx.Rollback()
	var payload []byte
	err = tx.QueryRow("SELECT payload FROM tenants WHERE store_key=$1 FOR UPDATE", id).Scan(&payload)
	if err == sql.ErrNoRows {
		return apiv1.Tenant{}, false, false
	}
	if err != nil {
		panic(fmt.Errorf("tenants update: %w", err))
	}
	t := tenantDecode(payload)
	if !f(&t) {
		return t, true, false
	}
	if _, err = tx.Exec("UPDATE tenants SET payload=$1 WHERE store_key=$2", tenantEncode(t), id); err != nil {
		panic(fmt.Errorf("tenants update: %w", err))
	}
	if err = tx.Commit(); err != nil {
		panic(fmt.Errorf("tenants update: %w", err))
	}
	return t, true, true
}
func (s *Tenants) Delete(id string) bool {
	r, err := s.db.Exec("DELETE FROM tenants WHERE store_key=$1", id)
	if err != nil {
		panic(fmt.Errorf("tenants delete: %w", err))
	}
	n, err := r.RowsAffected()
	if err != nil {
		panic(fmt.Errorf("tenants delete: %w", err))
	}
	return n != 0
}

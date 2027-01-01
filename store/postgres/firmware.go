package postgres

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

// Firmware shares the database and lifetime of its owning DB.
type Firmware struct{ db *pool }
type firmwareRecord struct {
	apiv1.Firmware
	Labels map[string]string `json:"labels"`
}

var _ apiv1.FirmwareStore = (*Firmware)(nil)
var _ apiv1.FirmwareContentStore = (*Firmware)(nil)

// Firmware returns a firmware store using the shared connection pool.
func (d *DB) Firmware() *Firmware { return &Firmware{db: d.db} }
func encodeFirmware(f apiv1.Firmware) ([]byte, error) {
	return json.Marshal(firmwareRecord{Firmware: f, Labels: f.Labels})
}
func decodeFirmware(b []byte) apiv1.Firmware {
	var r firmwareRecord
	if err := json.Unmarshal(b, &r); err != nil {
		panic(fmt.Errorf("firmware decode: %w", err))
	}
	r.Firmware.Labels = r.Labels
	return r.Firmware
}
func (s *Firmware) Create(tenant string, f apiv1.Firmware) error {
	b, err := encodeFirmware(f)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO firmware(tenant,id,payload) VALUES($1,$2,$3) ON CONFLICT(tenant,id) DO UPDATE SET payload=excluded.payload`, tenant, f.ID, b); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM firmware_content WHERE tenant=$1 AND id=$2`, tenant, f.ID); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Firmware) List(tenant string) []apiv1.Firmware {
	rows, err := s.db.Query(`SELECT payload FROM firmware WHERE tenant=$1 ORDER BY id`, tenant)
	if err != nil {
		panic(fmt.Errorf("firmware list: %w", err))
	}
	defer rows.Close()
	out := []apiv1.Firmware{}
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			panic(fmt.Errorf("firmware list: %w", err))
		}
		out = append(out, decodeFirmware(b))
	}
	if err := rows.Err(); err != nil {
		panic(fmt.Errorf("firmware list: %w", err))
	}
	return out
}
func (s *Firmware) Get(tenant, id string) (apiv1.Firmware, bool) {
	var b []byte
	err := s.db.QueryRow(`SELECT payload FROM firmware WHERE tenant=$1 AND id=$2`, tenant, id).Scan(&b)
	if err == sql.ErrNoRows {
		return apiv1.Firmware{}, false
	}
	if err != nil {
		panic(fmt.Errorf("firmware get: %w", err))
	}
	return decodeFirmware(b), true
}
func (s *Firmware) FirmwareOwner(id string) (string, bool) {
	rows, err := s.db.Query(`SELECT tenant FROM firmware WHERE id=$1 LIMIT 2`, id)
	if err != nil {
		panic(fmt.Errorf("firmware owner: %w", err))
	}
	defer rows.Close()
	var owner string
	count := 0
	for rows.Next() {
		if err := rows.Scan(&owner); err != nil {
			panic(fmt.Errorf("firmware owner: %w", err))
		}
		count++
	}
	if err := rows.Err(); err != nil {
		panic(fmt.Errorf("firmware owner: %w", err))
	}
	if count != 1 || owner == "" {
		return "", false
	}
	return owner, true
}
func (s *Firmware) Patch(tenant, id string, p apiv1.FirmwarePatch) (apiv1.Firmware, bool) {
	tx, err := s.db.Begin()
	if err != nil {
		panic(fmt.Errorf("firmware patch: %w", err))
	}
	defer tx.Rollback()
	var b []byte
	err = tx.QueryRow(`SELECT payload FROM firmware WHERE tenant=$1 AND id=$2 FOR UPDATE`, tenant, id).Scan(&b)
	if err == sql.ErrNoRows {
		return apiv1.Firmware{}, false
	}
	if err != nil {
		panic(fmt.Errorf("firmware patch: %w", err))
	}
	f := decodeFirmware(b)
	if p.Name != nil {
		f.Name = *p.Name
	}
	if p.Description != nil {
		f.Description = *p.Description
	}
	if p.Labels != nil {
		f.Labels = *p.Labels
	}
	b, err = encodeFirmware(f)
	if err != nil {
		panic(fmt.Errorf("firmware patch: %w", err))
	}
	if _, err = tx.Exec(`UPDATE firmware SET payload=$1 WHERE tenant=$2 AND id=$3`, b, tenant, id); err != nil {
		panic(fmt.Errorf("firmware patch: %w", err))
	}
	if err = tx.Commit(); err != nil {
		panic(fmt.Errorf("firmware patch: %w", err))
	}
	return decodeFirmware(b), true
}
func (s *Firmware) Delete(tenant, id string) (bool, bool) {
	result, err := s.db.Exec(`DELETE FROM firmware WHERE tenant=$1 AND id=$2`, tenant, id)
	if err != nil {
		panic(fmt.Errorf("firmware delete: %w", err))
	}
	n, err := result.RowsAffected()
	if err != nil {
		panic(fmt.Errorf("firmware delete: %w", err))
	}
	return n != 0, false
}
func (s *Firmware) FirmwareContentLimit() int64 { return 64 << 20 }
func (s *Firmware) FirmwareStorageBytes(tenant string) int64 {
	var n int64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(length(content)),0) FROM firmware_content WHERE tenant=$1`, tenant).Scan(&n); err != nil {
		panic(fmt.Errorf("firmware storage bytes: %w", err))
	}
	return n
}
func (s *Firmware) PutFirmwareContent(tenant, id string, data []byte) (bool, bool) {
	tx, err := s.db.withTransfer(int64(len(data))).Begin()
	if err != nil {
		panic(fmt.Errorf("firmware content: %w", err))
	}
	defer tx.Rollback()
	var b []byte
	err = tx.QueryRow(`SELECT payload FROM firmware WHERE tenant=$1 AND id=$2 FOR UPDATE`, tenant, id).Scan(&b)
	if err == sql.ErrNoRows {
		return false, false
	}
	if err != nil {
		panic(fmt.Errorf("firmware content: %w", err))
	}
	f := decodeFirmware(b)
	if f.Status == "ready" {
		return true, true
	}
	sum := sha256.Sum256(data)
	f.Status, f.Size, f.SHA256 = "ready", int64(len(data)), hex.EncodeToString(sum[:])
	b, err = encodeFirmware(f)
	if err != nil {
		panic(fmt.Errorf("firmware content: %w", err))
	}
	if _, err = tx.Exec(`UPDATE firmware SET payload=$1 WHERE tenant=$2 AND id=$3`, b, tenant, id); err != nil {
		panic(fmt.Errorf("firmware content: %w", err))
	}
	if data == nil {
		data = []byte{}
	}
	if _, err = tx.Exec(`INSERT INTO firmware_content(tenant,id,content) VALUES($1,$2,$3) ON CONFLICT(tenant,id) DO UPDATE SET content=excluded.content`, tenant, id, data); err != nil {
		panic(fmt.Errorf("firmware content: %w", err))
	}
	if err = tx.Commit(); err != nil {
		panic(fmt.Errorf("firmware content: %w", err))
	}
	return true, false
}
func (s *Firmware) ReadFirmwareRange(tenant, id string, offset, length int64) ([]byte, int64, string, bool) {
	if offset < 0 || offset == math.MaxInt64 || length < 0 {
		return nil, 0, "", false
	}
	var data, payload []byte
	var total int64
	err := s.db.QueryRow(`SELECT substring(c.content from LEAST($1::bigint,2147483647)::int for LEAST($2::bigint,2147483647)::int), length(c.content), f.payload FROM firmware_content c JOIN firmware f ON f.tenant=c.tenant AND f.id=c.id WHERE c.tenant=$3 AND c.id=$4`, offset+1, length, tenant, id).Scan(&data, &total, &payload)
	if err == sql.ErrNoRows {
		return nil, 0, "", false
	}
	if err != nil {
		panic(fmt.Errorf("firmware range: %w", err))
	}
	return data, total, decodeFirmware(payload).SHA256, true
}
func (s *Firmware) GetFirmwareContent(tenant, id string) ([]byte, bool) {
	var data []byte
	err := s.db.withTransfer(s.FirmwareContentLimit()).QueryRow(`SELECT content FROM firmware_content WHERE tenant=$1 AND id=$2`, tenant, id).Scan(&data)
	if err == sql.ErrNoRows {
		return nil, false
	}
	if err != nil {
		panic(fmt.Errorf("firmware content: %w", err))
	}
	return data, true
}

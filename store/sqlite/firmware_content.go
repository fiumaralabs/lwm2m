package sqlite

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

var _ apiv1.FirmwareContentStore = (*Firmware)(nil)

func (s *Firmware) FirmwareContentLimit() int64 { return 64 << 20 }

func (s *Firmware) FirmwareStorageBytes(tenant string) int64 {
	var total int64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(length(content)), 0) FROM firmware_content WHERE tenant=?`, tenant).Scan(&total); err != nil {
		panic(fmt.Errorf("firmware storage bytes: %w", err))
	}
	return total
}

func (s *Firmware) PutFirmwareContent(tenant, id string, data []byte) (bool, bool) {
	tx, err := s.db.Begin()
	if err != nil {
		panic(fmt.Errorf("firmware content: %w", err))
	}
	defer tx.Rollback()
	var b []byte
	err = tx.QueryRow(`SELECT payload FROM firmware WHERE tenant=? AND id=?`, tenant, id).Scan(&b)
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
	if _, err = tx.Exec(`UPDATE firmware SET payload=? WHERE tenant=? AND id=?`, string(b), tenant, id); err != nil {
		panic(fmt.Errorf("firmware content: %w", err))
	}
	// Ensure empty content is stored as an empty blob, not SQL NULL.
	if data == nil {
		data = []byte{}
	}
	if _, err = tx.Exec(`INSERT INTO firmware_content(tenant,id,content) VALUES(?,?,?) ON CONFLICT(tenant,id) DO UPDATE SET content=excluded.content`, tenant, id, data); err != nil {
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
	err := s.db.QueryRow(`SELECT substr(c.content, ?, ?), length(c.content), f.payload FROM firmware_content c JOIN firmware f ON f.tenant=c.tenant AND f.id=c.id WHERE c.tenant=? AND c.id=?`, offset+1, length, tenant, id).Scan(&data, &total, &payload)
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
	err := s.db.QueryRow(`SELECT content FROM firmware_content WHERE tenant=? AND id=?`, tenant, id).Scan(&data)
	if err == sql.ErrNoRows {
		return nil, false
	}
	if err != nil {
		panic(fmt.Errorf("firmware content: %w", err))
	}
	return data, true
}

package sqlite

import (
	"database/sql"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
)

// PSKOwnerSnapshot atomically resolves a PSK credential and its unique device
// owner. A missing credential, missing device, or ambiguous owner is a miss.
// The generation must be supplied to SetBound with the resulting session.
func (s *Devices) PSKOwnerSnapshot(identity string) (string, server.SecurityInfo, [16]byte, bool, error) {
	var tenant, endpoint, updated string
	var key, raw []byte
	var x509 bool
	var generation [16]byte
	err := s.db.QueryRow(`SELECT d.tenant, sec.endpoint, sec.psk_key, sec.x509, sec.updated_at, g.generation
 FROM security sec JOIN devices d ON d.endpoint=sec.endpoint
 JOIN credential_generations g ON g.tenant=d.tenant AND g.endpoint=d.endpoint
 WHERE sec.psk_identity=? AND sec.psk_identity<>''
 AND NOT EXISTS (SELECT 1 FROM devices other WHERE other.endpoint=d.endpoint AND other.tenant<>d.tenant)`, identity).Scan(&tenant, &endpoint, &key, &x509, &updated, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", server.SecurityInfo{}, generation, false, nil
	}
	if err != nil {
		return "", server.SecurityInfo{}, generation, false, err
	}
	if len(raw) != len(generation) {
		return "", server.SecurityInfo{}, generation, false, errors.New("sqlite: invalid credential generation")
	}
	copy(generation[:], raw)
	sec := server.SecurityInfo{Endpoint: endpoint, PSKIdentity: identity, PSKKey: key, X509: x509}
	if updated != "" {
		sec.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
		if err != nil {
			return "", server.SecurityInfo{}, [16]byte{}, false, errors.New("sqlite: invalid credential timestamp")
		}
	}
	return tenant, sec, generation, true, nil
}

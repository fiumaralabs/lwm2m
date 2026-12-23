package postgres

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

var _ store.CredentialSnapshots = (*Devices)(nil)

func (s *Devices) CredentialSnapshot(tenant, endpoint string) (server.SecurityInfo, [16]byte, bool, error) {
	var g [16]byte
	var raw, key []byte
	var ep, identity sql.NullString
	var x509 sql.NullBool
	var updated sql.NullTime
	var ambiguous bool
	err := s.db.QueryRow(`SELECT g.generation, sec.endpoint, sec.psk_identity, sec.psk_key, sec.x509, sec.updated_at,
 EXISTS(SELECT 1 FROM devices d WHERE d.endpoint=g.endpoint AND d.tenant<>g.tenant)
 FROM credential_generations g LEFT JOIN security sec ON sec.endpoint=g.endpoint
 WHERE g.tenant=$1 AND g.endpoint=$2`, tenant, endpoint).Scan(&raw, &ep, &identity, &key, &x509, &updated, &ambiguous)
	if errors.Is(err, sql.ErrNoRows) {
		return server.SecurityInfo{}, g, false, store.ErrDeviceNotFound
	}
	if err != nil || len(raw) != len(g) {
		return server.SecurityInfo{}, g, false, errors.New("postgres: credential snapshot failed")
	}
	copy(g[:], raw)
	if !ep.Valid {
		return server.SecurityInfo{}, g, false, nil
	}
	if ambiguous {
		return server.SecurityInfo{}, [16]byte{}, false, errors.New("postgres: ambiguous security credential owner")
	}
	return server.SecurityInfo{Endpoint: ep.String, PSKIdentity: identity.String, PSKKey: key, X509: x509.Bool, UpdatedAt: updated.Time.In(time.UTC)}, g, true, nil
}

func (s *Devices) OSCORECredentialSnapshot(tenant, endpoint string) (oscore.Params, [16]byte, bool, error) {
	var p oscore.Params
	var g [16]byte
	var raw, params []byte
	err := s.db.QueryRow(`SELECT g.generation, o.params FROM credential_generations g LEFT JOIN oscore_credentials o ON o.tenant=g.tenant AND o.endpoint=g.endpoint WHERE g.tenant=$1 AND g.endpoint=$2`, tenant, endpoint).Scan(&raw, &params)
	if errors.Is(err, sql.ErrNoRows) {
		return p, g, false, store.ErrDeviceNotFound
	}
	if err != nil || len(raw) != len(g) {
		return p, g, false, errors.New("postgres: OSCORE credential snapshot failed")
	}
	copy(g[:], raw)
	if params == nil {
		return p, g, false, nil
	}
	if json.Unmarshal(params, &p) != nil {
		return oscore.Params{}, [16]byte{}, false, errors.New("postgres: OSCORE credential snapshot failed")
	}
	return p, g, true, nil
}

package sqlite

import (
	"database/sql"
	_ "embed"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

//go:embed 040_credential_generation.sql
var credentialGenerationMigration string

func (s *Devices) CredentialSnapshot(tenant, endpoint string) (server.SecurityInfo, [16]byte, bool, error) {
	var g [16]byte
	var raw []byte
	var ep, identity, updated sql.NullString
	var key []byte
	var x509 sql.NullBool
	var ambiguous bool
	err := s.db.QueryRow(`SELECT g.generation, sec.endpoint, sec.psk_identity, sec.psk_key, sec.x509, sec.updated_at,
 EXISTS(SELECT 1 FROM devices d WHERE d.endpoint=g.endpoint AND d.tenant<>g.tenant)
 FROM credential_generations g LEFT JOIN security sec ON sec.endpoint=g.endpoint
 WHERE g.tenant=? AND g.endpoint=?`, tenant, endpoint).Scan(&raw, &ep, &identity, &key, &x509, &updated, &ambiguous)
	if errors.Is(err, sql.ErrNoRows) {
		return server.SecurityInfo{}, g, false, store.ErrDeviceNotFound
	}
	if err != nil || len(raw) != len(g) {
		return server.SecurityInfo{}, g, false, errors.New("sqlite: credential snapshot failed")
	}
	copy(g[:], raw)
	if !ep.Valid {
		return server.SecurityInfo{}, g, false, nil
	}
	if ambiguous {
		return server.SecurityInfo{}, [16]byte{}, false, errors.New("sqlite: ambiguous security credential owner")
	}
	sec := server.SecurityInfo{Endpoint: ep.String, PSKIdentity: identity.String, PSKKey: key, X509: x509.Bool}
	if updated.String != "" {
		sec.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated.String)
		if err != nil {
			return server.SecurityInfo{}, [16]byte{}, false, errors.New("sqlite: credential snapshot failed")
		}
	}
	return sec, g, true, nil
}

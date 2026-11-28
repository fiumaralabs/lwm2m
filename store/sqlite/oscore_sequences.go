package sqlite

import (
	"database/sql"
	_ "embed"
	"errors"

	"github.com/fiumaralabs/lwm2m/security/oscore"
)

//go:embed 033_oscore_sequences.sql
var oscoreSequencesMigration string

// ReserveSequence commits a disjoint range across all SQLite connections.
func (s *Devices) ReserveSequence(key [32]byte, count uint64) (uint64, error) {
	if count == 0 || count > oscore.MaxSequence+1 {
		return 0, oscore.ErrSequence
	}
	var high uint64
	err := s.db.QueryRow(`INSERT INTO oscore_sequences(fingerprint, high) VALUES (?, ?)
 ON CONFLICT(fingerprint) DO UPDATE SET high=high+excluded.high
 WHERE high <= ? RETURNING high`, key[:], count, uint64(oscore.MaxSequence+1)-count).Scan(&high)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, oscore.ErrSequence
	}
	if err != nil {
		return 0, err
	}
	return high - count, nil
}

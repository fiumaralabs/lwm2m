package postgres

import (
	"database/sql"
	"errors"

	"github.com/fiumaralabs/lwm2m/security/oscore"
)

// OSCORESequences reserves durable, disjoint ranges of OSCORE sequence numbers.
type OSCORESequences struct{ db *sql.DB }

// OSCORESequences returns a sequence store using the shared connection pool.
func (d *DB) OSCORESequences() oscore.SequenceStore { return &OSCORESequences{db: d.db} }

// ReserveSequence atomically reserves a range across database connections.
func (s *OSCORESequences) ReserveSequence(key [32]byte, count uint64) (uint64, error) {
	if count == 0 || count > oscore.MaxSequence+1 {
		return 0, oscore.ErrSequence
	}
	var high uint64
	err := s.db.QueryRow(`INSERT INTO oscore_sequences(fingerprint, high) VALUES ($1, $2)
 ON CONFLICT(fingerprint) DO UPDATE SET high=oscore_sequences.high+excluded.high
 WHERE oscore_sequences.high <= $3 RETURNING high`, key[:], int64(count), int64(oscore.MaxSequence+1-count)).Scan(&high)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, oscore.ErrSequence
	}
	if err != nil {
		return 0, err
	}
	return high - count, nil
}

var _ oscore.SequenceStore = (*OSCORESequences)(nil)

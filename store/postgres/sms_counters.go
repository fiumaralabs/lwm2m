package postgres

import (
	"database/sql"
	"errors"
	"math"

	"github.com/fiumaralabs/lwm2m/transport/sms"
)

var _ sms.CounterStore = (*Devices)(nil)

// NextSMSCounter atomically reserves a transmit counter across database connections.
func (s *Devices) NextSMSCounter(msisdn string, minimum, maximum uint64) (uint64, error) {
	if minimum > math.MaxInt64 || maximum > math.MaxInt64 {
		return 0, errors.New("sms: counter out of range")
	}
	var next uint64
	err := s.db.QueryRow(`INSERT INTO sms_counters (msisdn, tx) SELECT $1, GREATEST(1, $2::bigint) WHERE GREATEST(1, $2::bigint) <= $3
 ON CONFLICT(msisdn) DO UPDATE SET tx=GREATEST(sms_counters.tx::numeric+1, excluded.tx)
 WHERE GREATEST(sms_counters.tx::numeric+1, excluded.tx) <= $3 RETURNING tx`, msisdn, int64(minimum), int64(maximum)).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errors.New("sms: counter blocked")
	}
	return next, err
}

// AcceptSMSCounter atomically advances the receive replay barrier.
func (s *Devices) AcceptSMSCounter(msisdn string, counter uint64) (bool, error) {
	if counter > math.MaxInt64 {
		return false, errors.New("sms: counter out of range")
	}
	result, err := s.db.Exec(`INSERT INTO sms_counters (msisdn, rx) SELECT $1, $2::bigint WHERE $2::bigint > 0
 ON CONFLICT(msisdn) DO UPDATE SET rx=excluded.rx WHERE excluded.rx > sms_counters.rx`, msisdn, int64(counter))
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// LastSMSCounter returns the latest reserved transmit counter, or zero if absent.
func (s *Devices) LastSMSCounter(msisdn string) (uint64, error) {
	var n uint64
	err := s.db.QueryRow(`SELECT tx FROM sms_counters WHERE msisdn=$1`, msisdn).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

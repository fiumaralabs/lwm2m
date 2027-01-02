package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

func (*Devices) AtomicDeviceReplaySupported() {}

// ReplayDeviceCreate serializes a tenant/key across PostgreSQL connections and
// processes. It retains the first response below 500.
func (s *Devices) ReplayDeviceCreate(ctx context.Context, tenant, key string, run func() (int, http.Header, []byte)) (int, http.Header, []byte, error) {
	// The transaction holds only an advisory lock, not the device transaction.
	// JSON encodes the pair unambiguously before hashing.
	data, _ := json.Marshal([]string{tenant, key})
	hash := sha256.Sum256(data)
	lockID := int64(binary.BigEndian.Uint64(hash[:8]))
	// This connection stays in use while run needs others, so leave half of the
	// pool to them.
	slots := s.replaySlots
	if cap(slots) == 0 {
		return 0, nil, nil, errors.New("postgres: device create replay needs a pool of at least 2 connections")
	}
	timer := time.NewTimer(s.db.timeout)
	defer timer.Stop()
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return 0, nil, nil, ctx.Err()
	case <-s.db.end.failed.Done():
		return 0, nil, nil, errCallTimeout
	case <-timer.C:
		s.db.end.timedOut()
		return 0, nil, nil, errCallTimeout
	}
	tx, err := s.db.beginDetached(ctx)
	if err != nil {
		return 0, nil, nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, lockID); err != nil {
		return 0, nil, nil, err
	}
	status, header, body, err := readReplay(ctx, tx, tenant, key)
	if err == nil {
		return status, header, body, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, nil, nil, err
	}
	if _, err = s.db.ExecContext(ctx, `DELETE FROM device_replays WHERE tenant=$1 AND key=$2 AND expires <= $3`, tenant, key, time.Now().UnixNano()); err != nil {
		return 0, nil, nil, err
	}
	if _, err = s.db.ExecContext(ctx, `DELETE FROM device_replays WHERE ctid IN (SELECT ctid FROM device_replays WHERE expires <= $1 ORDER BY expires LIMIT 100 FOR UPDATE SKIP LOCKED)`, time.Now().UnixNano()); err != nil {
		return 0, nil, nil, err
	}
	status, header, body = run()
	persistCtx := context.WithoutCancel(ctx)
	storedStatus, storedHeader, storedBody, err := readReplay(persistCtx, tx, tenant, key)
	if err == nil {
		return storedStatus, storedHeader, storedBody, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, nil, nil, err
	}
	if status >= http.StatusInternalServerError {
		return status, header, body, nil // Not an outcome: a retry runs again.
	}
	if err = writeReplay(persistCtx, tx, tenant, key, status, header, body); err != nil {
		return 0, nil, nil, err
	}
	if err = tx.Commit(); err != nil {
		return 0, nil, nil, err
	}
	return status, header.Clone(), append([]byte(nil), body...), nil
}

func readReplay(ctx context.Context, tx *poolTx, tenant, key string) (int, http.Header, []byte, error) {
	var status int
	var encoded, body []byte
	err := tx.QueryRowContext(ctx, `SELECT status,header,body FROM device_replays WHERE tenant=$1 AND key=$2 AND expires>$3`, tenant, key, time.Now().UnixNano()).Scan(&status, &encoded, &body)
	if err != nil {
		return 0, nil, nil, err
	}
	var header http.Header
	if err = json.Unmarshal(encoded, &header); err != nil {
		return 0, nil, nil, err
	}
	return status, header, body, nil
}

func writeReplay(ctx context.Context, tx *poolTx, tenant, key string, status int, header http.Header, body []byte) error {
	encoded, err := json.Marshal(header)
	if err != nil {
		return err
	}
	if body == nil {
		body = []byte{}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO device_replays(tenant,key,status,header,body,expires) VALUES($1,$2,$3,$4,$5,$6)`, tenant, key, status, encoded, body, time.Now().Add(24*time.Hour).UnixNano())
	return err
}

// renderDeviceReplay renders the replay response of d, if ctx asks for one, and
// returns a function that stores it. Call it before the transaction starts:
// rendering can look up the registration, which takes another connection.
func renderDeviceReplay(ctx context.Context, tenant string, d store.Device) func(*poolTx) error {
	replay := store.DeviceCreateReplayFrom(ctx)
	if replay == nil {
		return func(*poolTx) error { return nil }
	}
	status, header, body := replay.Render(d)
	return func(tx *poolTx) error {
		return writeReplay(ctx, tx, tenant, replay.Key, status, header, body)
	}
}

// newDevice returns d as a create stores it.
func newDevice(d store.Device) store.Device {
	now := time.Now().UTC()
	d.CreatedAt, d.UpdatedAt, d.LastSeenAt = now, now, nil
	if d.Labels == nil {
		d.Labels = map[string]string{}
	}
	return d
}

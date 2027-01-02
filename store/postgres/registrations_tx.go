package postgres

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/fiumaralabs/lwm2m/server"
)

func insertRegistration(ctx context.Context, tx *poolTx, r *server.Registration, payload []byte) ([]byte, error) {
	if _, err := tx.ExecContext(ctx, "LOCK TABLE registrations IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return nil, err
	}
	var old []byte
	err := tx.QueryRowContext(ctx, "DELETE FROM registrations WHERE endpoint=$1 RETURNING payload", r.Endpoint).Scan(&old)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO registrations(id,endpoint,payload) VALUES($1,$2,$3)", r.ID, r.Endpoint, payload)
	return old, err
}

// AddTx inserts the registration in the caller's transaction without finishing it.
func (s *Registrations) AddTx(ctx context.Context, tx *sql.Tx, r *server.Registration) (*server.Registration, error) {
	payload, _, err := encodeRegistration(r)
	if err != nil {
		return nil, err
	}
	old, err := insertRegistration(ctx, &poolTx{tx, &limit{timeout: s.db.timeout, pool: s.db.end}}, r, payload)
	if err != nil {
		return nil, err
	}
	s.scheduleReconcile()
	if old == nil {
		return nil, nil
	}
	// Decode without touching the live cache before the caller commits.
	detached := &Registrations{live: make(map[string]liveRegistration)}
	return detached.decode(old)
}

// PublishCommitted attaches a live peer only if the registration still exists.
// If that cannot be read, the peer stays detached until the next Update.
func (s *Registrations) PublishCommitted(r *server.Registration) {
	if err := s.lock(); err != nil {
		logUnavailable(unavailable("registration publish", err))
		return
	}
	defer s.unlock()
	if s.live[r.ID].registration == r {
		return // AddChecked attached it already.
	}
	var payload []byte
	err := s.db.QueryRow("SELECT payload FROM registrations WHERE id=$1", r.ID).Scan(&payload)
	if err == sql.ErrNoRows {
		return
	}
	var record registrationRecord
	if err == nil {
		err = json.Unmarshal(payload, &record)
	}
	if err != nil {
		logUnavailable(unavailable("registration publish", err))
		return
	}
	if record.Registration.Endpoint != r.Endpoint {
		return
	}
	for id, live := range s.live {
		if live.registration.Endpoint == r.Endpoint {
			delete(s.live, id)
		}
	}
	s.live[r.ID] = liveRegistration{record.Token, r}
}

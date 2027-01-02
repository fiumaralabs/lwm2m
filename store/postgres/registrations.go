package postgres

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
)

// Registrations persists registrations while retaining live transport peers in memory.
// The Checked methods return storage errors. The plain server.Store methods
// cannot, so they log the error and report nothing found or nothing changed.
type Registrations struct {
	db   *pool
	mu   chan struct{} // Holds a value while locked; see lock.
	live map[string]liveRegistration

	reconcileMu sync.Mutex
	reconciling bool
	dirty       bool
}
type liveRegistration struct {
	token        string
	registration *server.Registration
}
type registrationRecord struct {
	Registration            server.Registration
	AddressNetwork, Address string
	Certificate             []byte
	Token                   string
}
type registrationAddr struct{ network, address string }

func (a registrationAddr) Network() string { return a.network }
func (a registrationAddr) String() string  { return a.address }

var _ net.Addr = registrationAddr{}
var (
	_ server.Store        = (*Registrations)(nil)
	_ server.CheckedStore = (*Registrations)(nil)
	_ server.CheckedAdder = (*Registrations)(nil)
)

// Registrations returns a registration store using the shared pool.
func (d *DB) Registrations() server.Store {
	return &Registrations{db: d.db, mu: make(chan struct{}, 1), live: make(map[string]liveRegistration)}
}

// lock waits at most for the call timeout: the holder can be waiting for
// PostgreSQL, with many callers queued behind it.
func (s *Registrations) lock() error {
	timer := time.NewTimer(s.db.timeout)
	defer timer.Stop()
	select {
	case s.mu <- struct{}{}:
		return nil
	case <-s.db.end.failed.Done():
		return errCallTimeout
	case <-timer.C:
		s.db.end.timedOut()
		return errCallTimeout
	}
}
func (s *Registrations) unlock() { <-s.mu }

// unavailable marks a storage error as temporary for the server; nil stays nil.
// pgx leaves the password out of its connection errors.
func unavailable(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("postgres %s: %w: %w", op, server.ErrRegistrationUnavailable, err)
}

func logUnavailable(err error) {
	if err != nil {
		log.Print(err)
	}
}

func encodeRegistration(r *server.Registration) ([]byte, string, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, "", err
	}
	record := registrationRecord{Registration: *r, Token: hex.EncodeToString(token[:])}
	if r.Addr != nil {
		record.AddressNetwork, record.Address = r.Addr.Network(), r.Addr.String()
	}
	record.Registration.Addr = nil
	if r.Identity.Cert != nil {
		record.Certificate = r.Identity.Cert.Raw
		record.Registration.Identity.Cert = nil
	}
	b, err := json.Marshal(record)
	return b, record.Token, err
}
func (s *Registrations) decode(b []byte) (*server.Registration, error) {
	var record registrationRecord
	if err := json.Unmarshal(b, &record); err != nil {
		return nil, err
	}
	if live, ok := s.live[record.Registration.ID]; ok && live.token == record.Token {
		return live.registration, nil
	}
	delete(s.live, record.Registration.ID)
	if record.Address != "" {
		record.Registration.Addr = registrationAddr{record.AddressNetwork, record.Address}
	}
	if len(record.Certificate) > 0 {
		cert, err := x509.ParseCertificate(record.Certificate)
		if err != nil {
			return nil, err
		}
		record.Registration.Identity.Cert = cert
	}
	return &record.Registration, nil
}

// Add cannot report a failed write; use AddChecked where that matters.
func (s *Registrations) Add(r *server.Registration) *server.Registration {
	old, err := s.AddChecked(r)
	logUnavailable(err)
	return old
}

// AddChecked stores r, or returns an error and keeps the previous registration.
func (s *Registrations) AddChecked(r *server.Registration) (*server.Registration, error) {
	old, err := s.add(r)
	return old, unavailable("registration add", err)
}
func (s *Registrations) add(r *server.Registration) (*server.Registration, error) {
	if err := s.lock(); err != nil {
		return nil, err
	}
	defer s.unlock()
	payload, token, err := encodeRegistration(r)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	oldPayload, err := insertRegistration(context.Background(), tx, r, payload)
	if err != nil {
		return nil, err
	}
	var old *server.Registration
	if oldPayload != nil {
		if old, err = s.decode(oldPayload); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for id, live := range s.live {
		if live.registration.Endpoint == r.Endpoint {
			delete(s.live, id)
		}
	}
	s.live[r.ID] = liveRegistration{token, r}
	return old, nil
}
func (s *Registrations) lookup(query, value string, byEndpoint bool) (*server.Registration, bool, error) {
	if err := s.lock(); err != nil {
		return nil, false, unavailable("registration lookup", err)
	}
	defer s.unlock()
	var payload []byte
	err := s.db.QueryRow(query, value).Scan(&payload)
	if err == sql.ErrNoRows {
		if byEndpoint {
			for id, live := range s.live {
				if live.registration.Endpoint == value {
					delete(s.live, id)
				}
			}
		} else {
			delete(s.live, value)
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, false, unavailable("registration lookup", err)
	}
	r, err := s.decode(payload)
	if err != nil {
		return nil, false, unavailable("registration lookup", err)
	}
	if byEndpoint {
		for id, live := range s.live {
			if live.registration.Endpoint == value && id != r.ID {
				delete(s.live, id)
			}
		}
	}
	return r, true, nil
}
func (s *Registrations) ByID(id string) (*server.Registration, bool) {
	r, ok, err := s.ByIDChecked(id)
	logUnavailable(err)
	return r, ok
}
func (s *Registrations) ByIDChecked(id string) (*server.Registration, bool, error) {
	return s.lookup("SELECT payload FROM registrations WHERE id=$1", id, false)
}
func (s *Registrations) ByEndpoint(ep string) (*server.Registration, bool) {
	r, ok, err := s.ByEndpointChecked(ep)
	logUnavailable(err)
	return r, ok
}
func (s *Registrations) ByEndpointChecked(ep string) (*server.Registration, bool, error) {
	return s.lookup("SELECT payload FROM registrations WHERE endpoint=$1", ep, true)
}
func (s *Registrations) Update(r *server.Registration) bool {
	ok, err := s.UpdateChecked(r)
	logUnavailable(err)
	return ok
}
func (s *Registrations) UpdateChecked(r *server.Registration) (bool, error) {
	ok, err := s.update(r)
	return ok, unavailable("registration update", err)
}
func (s *Registrations) update(r *server.Registration) (bool, error) {
	if err := s.lock(); err != nil {
		return false, err
	}
	defer s.unlock()
	payload, token, err := encodeRegistration(r)
	if err != nil {
		return false, err
	}
	res, err := s.db.Exec("UPDATE registrations SET payload=$1 WHERE id=$2", payload, r.ID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		delete(s.live, r.ID)
		return false, nil
	}
	s.live[r.ID] = liveRegistration{token, r}
	return true, nil
}
func (s *Registrations) Remove(id string) (*server.Registration, bool) {
	r, ok, err := s.RemoveChecked(id)
	logUnavailable(err)
	return r, ok
}
func (s *Registrations) RemoveChecked(id string) (*server.Registration, bool, error) {
	if err := s.lock(); err != nil {
		return nil, false, unavailable("registration remove", err)
	}
	defer s.unlock()
	var payload []byte
	err := s.db.QueryRow("DELETE FROM registrations WHERE id=$1 RETURNING payload", id).Scan(&payload)
	if err == sql.ErrNoRows {
		delete(s.live, id)
		return nil, false, nil
	}
	if err != nil {
		return nil, false, unavailable("registration remove", err)
	}
	r, err := s.decode(payload)
	delete(s.live, id)
	if err != nil {
		return nil, false, unavailable("registration remove", err)
	}
	return r, true, nil
}
func (s *Registrations) All() []*server.Registration {
	out, err := s.AllChecked()
	logUnavailable(err)
	return out
}
func (s *Registrations) AllChecked() ([]*server.Registration, error) {
	out, err := s.all()
	return out, unavailable("registration list", err)
}
func (s *Registrations) all() ([]*server.Registration, error) {
	if err := s.lock(); err != nil {
		return nil, err
	}
	defer s.unlock()
	rows, err := s.db.Query("SELECT payload FROM registrations")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*server.Registration{}
	seen := make(map[string]bool)
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		r, err := s.decode(b)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
		seen[r.ID] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for id := range s.live {
		if !seen[id] {
			delete(s.live, id)
		}
	}
	return out, nil
}

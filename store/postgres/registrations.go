package postgres

import (
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net"
	"sync"

	"github.com/fiumaralabs/lwm2m/server"
)

// Registrations persists registrations while retaining live transport peers in memory.
// Storage errors panic because server.Store cannot return errors.
type Registrations struct {
	db   *sql.DB
	mu   sync.Mutex
	live map[string]liveRegistration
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
var _ server.Store = (*Registrations)(nil)

// Registrations returns a registration store using the shared pool.
func (d *DB) Registrations() server.Store {
	return &Registrations{db: d.db, live: make(map[string]liveRegistration)}
}

func registrationMust(err error) {
	if err != nil {
		panic(err)
	}
}
func encodeRegistration(r *server.Registration) ([]byte, string) {
	var token [16]byte
	_, err := rand.Read(token[:])
	registrationMust(err)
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
	registrationMust(err)
	return b, record.Token
}
func (s *Registrations) decode(b []byte) *server.Registration {
	var record registrationRecord
	registrationMust(json.Unmarshal(b, &record))
	if live, ok := s.live[record.Registration.ID]; ok && live.token == record.Token {
		return live.registration
	}
	if record.Address != "" {
		record.Registration.Addr = registrationAddr{record.AddressNetwork, record.Address}
	}
	if len(record.Certificate) > 0 {
		cert, err := x509.ParseCertificate(record.Certificate)
		registrationMust(err)
		record.Registration.Identity.Cert = cert
	}
	return &record.Registration
}
func (s *Registrations) Add(r *server.Registration) *server.Registration {
	s.mu.Lock()
	defer s.mu.Unlock()
	payload, token := encodeRegistration(r)
	tx, err := s.db.Begin()
	registrationMust(err)
	defer tx.Rollback()
	// Serialize replacements across independent store instances, including absent endpoints.
	_, err = tx.Exec("LOCK TABLE registrations IN SHARE ROW EXCLUSIVE MODE")
	registrationMust(err)
	var oldPayload []byte
	err = tx.QueryRow("DELETE FROM registrations WHERE endpoint=$1 RETURNING payload", r.Endpoint).Scan(&oldPayload)
	if err != sql.ErrNoRows {
		registrationMust(err)
	}
	_, err = tx.Exec("INSERT INTO registrations(id,endpoint,payload) VALUES($1,$2,$3)", r.ID, r.Endpoint, payload)
	registrationMust(err)
	registrationMust(tx.Commit())
	var old *server.Registration
	if oldPayload != nil {
		old = s.decode(oldPayload)
		delete(s.live, old.ID)
	}
	s.live[r.ID] = liveRegistration{token, r}
	return old
}
func (s *Registrations) lookup(query, value string) (*server.Registration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var payload []byte
	err := s.db.QueryRow(query, value).Scan(&payload)
	if err == sql.ErrNoRows {
		return nil, false
	}
	registrationMust(err)
	return s.decode(payload), true
}
func (s *Registrations) ByID(id string) (*server.Registration, bool) {
	return s.lookup("SELECT payload FROM registrations WHERE id=$1", id)
}
func (s *Registrations) ByEndpoint(ep string) (*server.Registration, bool) {
	return s.lookup("SELECT payload FROM registrations WHERE endpoint=$1", ep)
}
func (s *Registrations) Update(r *server.Registration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	payload, token := encodeRegistration(r)
	res, err := s.db.Exec("UPDATE registrations SET payload=$1 WHERE id=$2", payload, r.ID)
	registrationMust(err)
	n, err := res.RowsAffected()
	registrationMust(err)
	if n == 0 {
		return false
	}
	s.live[r.ID] = liveRegistration{token, r}
	return true
}
func (s *Registrations) Remove(id string) (*server.Registration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var payload []byte
	err := s.db.QueryRow("DELETE FROM registrations WHERE id=$1 RETURNING payload", id).Scan(&payload)
	if err == sql.ErrNoRows {
		return nil, false
	}
	registrationMust(err)
	r := s.decode(payload)
	delete(s.live, id)
	return r, true
}
func (s *Registrations) All() []*server.Registration {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query("SELECT payload FROM registrations")
	registrationMust(err)
	defer rows.Close()
	out := []*server.Registration{}
	for rows.Next() {
		var b []byte
		registrationMust(rows.Scan(&b))
		out = append(out, s.decode(b))
	}
	registrationMust(rows.Err())
	return out
}

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
)

type pendingRegister struct {
	id string
	at time.Time
}

type pendingReceiptStore interface {
	PendingUplink(context.Context, string, string, string, time.Time) (time.Time, error)
	CompletePendingUplink(context.Context, string, string, string, time.Time) error
}

type admittingRegistrations struct {
	Registrations
	pendingReceipts  pendingReceiptStore
	hook             *admissionHook
	mu               sync.Mutex
	uplinkLocks      [64]sync.Mutex
	uplinkPending    [64]map[[32]byte]pendingUplink
	pending          map[[32]byte]pendingRegister
	restoredNoSec    map[string]string
	restoredFallback map[string]struct{}
}

func newAdmittingRegistrations(registrations Registrations, hook *admissionHook) *admittingRegistrations {
	var identities []string
	nosec := make(map[string]string)
	restored, err := server.Checked(registrations).AllChecked()
	if err != nil {
		// Starting without them would demand new admissions from known devices.
		log.Fatalf("load registrations: %v", err)
	}
	for _, reg := range restored {
		if reg.Identity.Mode == server.ModeNoSec && reg.Identity.Addr != "" {
			nosec[reg.Endpoint] = reg.Identity.Addr
		}
		if id, err := admissionIdentity(reg.Endpoint, reg.Identity); err == nil {
			hook.admitted.Store(id, struct{}{})
			identities = append(identities, id)
		}
	}
	s := &admittingRegistrations{Registrations: registrations, pendingReceipts: registrations, hook: hook, restoredNoSec: nosec}
	if err := hook.store().GrandfatherIdentities(context.Background(), "default", identities); err != nil {
		log.Printf("admission: could not persist restored identities: %v", err)
		s.restoredFallback = make(map[string]struct{}, len(identities))
		for _, id := range identities {
			s.restoredFallback[id] = struct{}{}
		}
	}
	return s
}

func admissionIdentity(endpoint string, identity server.Identity) (string, error) {
	// Admission identities must be based on transport-authenticated credentials.
	if !identity.Secure() {
		return "", errors.New("admission requires authenticated identity")
	}
	identity.Addr = ""
	identity.CertCN = ""
	var credential []byte
	switch identity.Mode {
	case server.ModeBroker:
		credential = []byte(identity.BrokerPrincipal)
	case server.ModeOSCORE:
		credential = []byte(fmt.Sprintf("%x/%x", identity.OSCOREIDContext, identity.OSCORESenderID))
	case server.ModePSK:
		credential = []byte(identity.PSKIdentity)
	case server.ModeRPK:
		credential = identity.PublicKey
	case server.ModeX509:
		if identity.Cert != nil {
			credential = identity.Cert.Raw
		}
	}
	if len(credential) == 0 {
		return "", errors.New("admission: empty authenticated identity")
	}
	encoded, _ := json.Marshal(struct {
		Mode       server.SecurityMode
		Endpoint   string
		Credential []byte
	}{identity.Mode, endpoint, credential})
	identityHash := sha256.Sum256(encoded)
	return hex.EncodeToString(identityHash[:]), nil
}

var _ server.CheckedStore = (*admittingRegistrations)(nil)

func (s *admittingRegistrations) ByIDChecked(id string) (*server.Registration, bool, error) {
	return server.Checked(s.Registrations).ByIDChecked(id)
}

func (s *admittingRegistrations) ByEndpointChecked(ep string) (*server.Registration, bool, error) {
	return server.Checked(s.Registrations).ByEndpointChecked(ep)
}

func (s *admittingRegistrations) UpdateChecked(r *server.Registration) (bool, error) {
	return server.Checked(s.Registrations).UpdateChecked(r)
}

func (s *admittingRegistrations) AllChecked() ([]*server.Registration, error) {
	return server.Checked(s.Registrations).AllChecked()
}

// Remove is RemoveChecked for callers that cannot handle an error.
func (s *admittingRegistrations) Remove(registrationID string) (*server.Registration, bool) {
	reg, ok, err := s.RemoveChecked(registrationID)
	if err != nil {
		log.Printf("remove registration: %v", err)
	}
	return reg, ok
}

// RemoveChecked preserves the restored registration until its admission is durable.
// This lets expiration or deregistration retry after a temporary write failure.
func (s *admittingRegistrations) RemoveChecked(registrationID string) (*server.Registration, bool, error) {
	reg, ok, err := s.ByIDChecked(registrationID)
	if err != nil {
		return nil, false, err
	}
	if ok {
		if id, err := admissionIdentity(reg.Endpoint, reg.Identity); err == nil {
			if _, fallback := s.restoredFallback[id]; fallback {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				admitted, err := s.hook.store().IsAdmitted(ctx, "default", id, "")
				if err == nil && !admitted {
					err = s.hook.store().GrandfatherIdentities(ctx, "default", []string{id})
				}
				cancel()
				if err != nil {
					log.Printf("admission: cannot remove restored registration before persisting identity: %v", err)
					return nil, false, nil
				}
			}
		}
	}
	return server.Checked(s.Registrations).RemoveChecked(registrationID)
}

// addTx retains a restored identity if this transaction replaces its last registration.
func (s *admittingRegistrations) addTx(ctx context.Context, tx *sql.Tx, reg *server.Registration) (*server.Registration, error) {
	old, err := s.Registrations.AddTx(ctx, tx, reg)
	if err != nil || old == nil {
		return old, err
	}
	id, err := admissionIdentity(old.Endpoint, old.Identity)
	if err != nil {
		return old, nil
	}
	if _, fallback := s.restoredFallback[id]; fallback {
		newID, _ := admissionIdentity(reg.Endpoint, reg.Identity)
		if id != newID {
			err = s.hook.retainIdentity(ctx, tx, id)
		}
	}
	return old, err
}

func (s *admittingRegistrations) AdmittedIngress(endpoint string, identity server.Identity) bool {
	if identity.Mode == server.ModeNoSec {
		addr, ok := s.restoredNoSec[endpoint]
		return ok && addr != "" && addr == identity.Addr
	}
	id, err := admissionIdentity(endpoint, identity)
	if err != nil {
		return false
	}
	_, ok := s.hook.admitted.Load(id)
	return ok
}

func (s *admittingRegistrations) AddCheckedContext(c server.RegisterContext, reg *server.Registration) (*server.Registration, error) {
	// NoSec has no authenticated principal. Only the exact endpoint and address
	// restored at startup may register again; this is a compatibility
	// exception, not authentication of a new device.
	if c.Identity.Mode == server.ModeNoSec && s.AdmittedIngress(c.Endpoint, c.Identity) {
		existing, found, err := s.ByEndpointChecked(c.Endpoint)
		if err != nil {
			return nil, err
		}
		if !found || existing.Identity.Equal(c.Identity) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var old *server.Registration
			err := s.hook.store().CommitRestored(ctx, func(tx *sql.Tx) error {
				var e error
				old, e = s.addTx(ctx, tx, reg)
				return e
			})
			if err != nil {
				return nil, server.ErrRegistrationUnavailable
			}
			return old, nil
		}
	}
	identityID, err := admissionIdentity(c.Endpoint, c.Identity)
	if err != nil {
		return nil, err
	}
	fingerprint := hex.EncodeToString(c.Fingerprint[:])
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, ok := s.restoredFallback[identityID]; ok {
		existing, found, err := s.ByEndpointChecked(c.Endpoint)
		if err != nil {
			return nil, err
		}
		if !found || existing.Identity.Equal(c.Identity) {
			// Keep accepting restored devices during a transient write failure, but
			// retry the durable identity as soon as the store can accept it.
			if err := s.hook.store().GrandfatherIdentities(ctx, "default", []string{identityID}); err != nil {
				log.Printf("admission: could not persist restored identity: %v", err)
			}
			var old *server.Registration
			err := s.hook.store().CommitRestored(ctx, func(tx *sql.Tx) error {
				var e error
				old, e = s.addTx(ctx, tx, reg)
				return e
			})
			if err != nil {
				return nil, server.ErrRegistrationUnavailable
			}
			return old, nil
		}
	}
	admitted, err := s.hook.store().IsAdmitted(ctx, "default", identityID, fingerprint)
	if err != nil {
		return nil, server.ErrRegistrationUnavailable
	}
	var exchangeID string
	// Existing admissions do not need policy retry state and must not compete
	// with pending new-device exchanges for capacity.
	if c.Exchange != nil && !admitted {
		s.mu.Lock()
		if s.pending == nil {
			s.pending = make(map[[32]byte]pendingRegister)
		}
		now := time.Now()
		for k, v := range s.pending {
			if now.Sub(v.at) >= 247*time.Second {
				delete(s.pending, k)
			}
		}
		entry := s.pending[*c.Exchange]
		if entry.id == "" && len(s.pending) >= 100000 {
			s.mu.Unlock()
			return nil, server.ErrRegistrationUnavailable
		}
		if entry.id == "" {
			var id [16]byte
			if _, err := rand.Read(id[:]); err != nil {
				s.mu.Unlock()
				return nil, server.ErrRegistrationUnavailable
			}
			entry = pendingRegister{hex.EncodeToString(id[:]), now}
			s.pending[*c.Exchange] = entry
		}
		exchangeID = entry.id
		s.mu.Unlock()
	} else {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return nil, server.ErrRegistrationUnavailable
		}
		exchangeID = hex.EncodeToString(id[:])
	}
	var old *server.Registration
	effect := func(tx *sql.Tx) error { var e error; old, e = s.addTx(ctx, tx, reg); return e }
	if admitted {
		err = s.hook.store().CommitExisting(ctx, exchangeID, "default", identityID, fingerprint, fingerprint, effect)
	} else {
		decision, e := s.hook.client.Decide(ctx, admission.Request{TenantID: "default", IdentityID: identityID, ExchangeID: exchangeID, Operation: "Register", RequestFingerprint: fingerprint, ObservedAt: time.Now().UTC()})
		if e != nil {
			return nil, server.ErrRegistrationUnavailable
		}
		if !decision.Admitted {
			return nil, errors.New("admission denied")
		}
		decision.Binding.Endpoint = c.Endpoint
		err = s.hook.store().CommitAdmitted(ctx, decision.Binding, decision.Receipt, effect)
	}
	if err != nil {
		return nil, server.ErrRegistrationUnavailable
	}
	s.hook.admitted.Store(identityID, struct{}{})
	if c.Exchange != nil && !admitted {
		s.mu.Lock()
		delete(s.pending, *c.Exchange)
		s.mu.Unlock()
	}
	return old, nil
}

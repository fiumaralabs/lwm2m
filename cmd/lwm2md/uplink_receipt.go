package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/server"
)

func (s *admittingRegistrations) ProcessUplink(reg *server.Registration, peer server.Peer, m *server.Message, operation string, at time.Time, effect func()) (bool, error) {
	if !peer.Identity().Secure() {
		effect()
		return true, nil
	}
	id, err := admissionIdentity(reg.Endpoint, peer.Identity())
	if err != nil {
		return false, err
	}
	exchange := ""
	if m.MessageID != nil {
		addr := ""
		if peer.RemoteAddr() != nil {
			addr = peer.RemoteAddr().Network() + ":" + peer.RemoteAddr().String()
		}
		exchange = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", peer.Binding(), addr, *m.MessageID))))
	}
	key := sha256.Sum256([]byte(id + "/" + exchange))
	lock := &s.uplinkLocks[int(key[0])%len(s.uplinkLocks)]
	lock.Lock()
	defer lock.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	fresh := true
	process := func() error {
		seen, lookupErr := s.hook.bindings.HasUplink(ctx, "default", id, exchange, at)
		if lookupErr == nil && seen {
			fresh = false
			return nil
		}
		effect()
		if lookupErr == nil {
			_, lookupErr = s.hook.bindings.RecordCompletedUplink(ctx, "default", id, exchange, operation, at)
		}
		if lookupErr != nil {
			obs.Process.ReceiptPersistFailure()
			log.Printf("admission: uplink receipt persistence failed; effect ran without receipt: %v", lookupErr)
		}
		return nil
	}
	if guarded, ok := peer.(server.GuardedPeer); ok {
		err = guarded.Guard(process)
	} else {
		err = process()
	}
	return fresh, err
}

func (s *admittingRegistrations) RecordUplink(reg *server.Registration, peer server.Peer, m *server.Message, operation string, at time.Time) (bool, error) {
	// Restored NoSec compatibility is not an authenticated admission.
	if !peer.Identity().Secure() {
		return true, nil
	}
	id, err := admissionIdentity(reg.Endpoint, peer.Identity())
	if err != nil {
		return false, err
	}
	exchange := ""
	if m.MessageID != nil {
		addr := ""
		if peer.RemoteAddr() != nil {
			addr = peer.RemoteAddr().Network() + ":" + peer.RemoteAddr().String()
		}
		exchange = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", peer.Binding(), addr, *m.MessageID))))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var fresh bool
	commit := func() error {
		var e error
		for attempt := 0; attempt < 3; attempt++ {
			fresh, e = s.hook.bindings.RecordUplink(ctx, "default", id, exchange, operation, at)
			if e == nil || ctx.Err() != nil {
				break
			}
		}
		if e != nil {
			obs.Process.ReceiptPersistFailure()
			if operation == "send" {
				log.Printf("admission: uplink receipt persistence failed; rejecting Send: %v", e)
				return e
			}
			log.Printf("admission: uplink receipt persistence failed; accepting message without receipt: %v", e)
			fresh = true
		}
		return nil
	}
	if guarded, ok := peer.(server.GuardedPeer); ok {
		err = guarded.Guard(commit)
	} else {
		err = commit()
	}
	return fresh, err
}

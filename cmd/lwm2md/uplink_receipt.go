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

func (s *admittingRegistrations) ProcessUplink(reg *server.Registration, peer server.Peer, m *server.Message, operation string, at time.Time, effect func() error) (bool, error) {
	fresh, err, _ := s.ProcessUplinkDetailed(reg, peer, m, operation, at, effect)
	return fresh, err
}

func (s *admittingRegistrations) ProcessUplinkDetailed(reg *server.Registration, peer server.Peer, m *server.Message, operation string, at time.Time, effect func() error) (bool, error, string) {
	if !peer.Identity().Secure() {
		if err := effect(); err != nil {
			log.Printf("uplink effect failed: %v", err)
			return true, nil, "error"
		}
		return true, nil, "skipped"
	}
	id, err := admissionIdentity(reg.Endpoint, peer.Identity())
	if err != nil {
		return false, err, "error"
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
	outcome := "recorded"
	process := func() error {
		seen, lookupErr := s.hook.bindings.HasUplink(ctx, "default", id, exchange, at)
		if lookupErr != nil {
			if err := s.hook.bindings.MarkPendingReceiptGap(ctx, "default", at, at, "receipt_lookup_failed"); err != nil {
				return fmt.Errorf("admission: cannot publish receipt lookup gap: %w", err)
			}
		}
		if lookupErr == nil && seen {
			fresh = false
			outcome = "duplicate"
			return nil
		}
		if err := s.hook.bindings.AdvanceReceiptRun(ctx, at); err != nil {
			return fmt.Errorf("admission: cannot cover uplink effect: %w", err)
		}
		if err := effect(); err != nil {
			outcome = "error"
			log.Printf("uplink effect failed; receipt not recorded: %v", err)
			if gapErr := s.hook.bindings.MarkPendingReceiptGap(ctx, "default", at, at, "effect_failed"); gapErr != nil {
				return fmt.Errorf("admission: cannot publish effect failure gap: %w", gapErr)
			}
			return nil
		}
		if lookupErr == nil {
			var recorded bool
			recorded, lookupErr = s.hook.bindings.RecordCompletedUplink(ctx, "default", id, exchange, operation, at)
			if lookupErr != nil {
				obs.Process.ReceiptPersistFailure()
				return fmt.Errorf("admission: cannot commit completed uplink receipt: %w", lookupErr)
			}
			if !recorded {
				outcome = "duplicate"
			}
		}
		if lookupErr != nil {
			outcome = "error"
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
	if err != nil {
		outcome = "error"
	}
	return fresh, err, outcome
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
			log.Printf("admission: uplink receipt persistence failed; rejecting %s: %v", operation, e)
			return e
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

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

type memoryReceiptRegistrations struct {
	server.Store
	pending   memory.Devices
	mu        sync.Mutex
	completed map[[32]byte]time.Time
	locks     [64]sync.Mutex
}

func newMemoryReceiptRegistrations(regs server.Store) *memoryReceiptRegistrations {
	return &memoryReceiptRegistrations{Store: regs, completed: make(map[[32]byte]time.Time)}
}

func (s *memoryReceiptRegistrations) ProcessUplink(reg *server.Registration, peer server.Peer, m *server.Message, op string, at time.Time, effect func() error) (bool, error) {
	fresh, err, _ := s.ProcessUplinkKeyed(reg, peer, m, op, at, func(string) error { return effect() })
	return fresh, err
}

func (s *memoryReceiptRegistrations) ProcessUplinkKeyed(reg *server.Registration, peer server.Peer, m *server.Message, op string, at time.Time, effect func(string) error) (bool, error, string) {
	if !peer.Identity().Secure() {
		if err := effect(""); err != nil {
			return true, err, "error"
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
	lock := &s.locks[int(key[0])%len(s.locks)]
	lock.Lock()
	defer lock.Unlock()
	fresh, outcome := true, "recorded"
	process := func() error {
		s.mu.Lock()
		for k, accepted := range s.completed {
			if !accepted.After(at.Add(-247 * time.Second)) {
				delete(s.completed, k)
			}
		}
		_, seen := s.completed[key]
		s.mu.Unlock()
		if exchange != "" && seen {
			fresh, outcome = false, "duplicate"
			return nil
		}
		accepted := at
		receiptKey := ""
		if exchange != "" && op == "notify" {
			var err error
			accepted, err = s.pending.PendingUplink(context.Background(), "default", id, exchange, at)
			if err != nil {
				return err
			}
			receiptKey = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q/%q/%q/%d", "default", id, exchange, accepted.UnixNano()))))
		}
		if err := effect(receiptKey); err != nil {
			outcome = "error"
			return err
		}
		if exchange != "" {
			s.mu.Lock()
			s.completed[key] = accepted
			s.mu.Unlock()
			if op == "notify" {
				return s.pending.CompletePendingUplink(context.Background(), "default", id, exchange, accepted)
			}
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

type pendingUplink struct {
	key string
	at  time.Time
}

func (s *admittingRegistrations) pendingReceiptStore() pendingReceiptStore {
	if s.pendingReceipts != nil {
		return s.pendingReceipts
	}
	return s.Registrations
}

func (s *admittingRegistrations) ProcessUplink(reg *server.Registration, peer server.Peer, m *server.Message, operation string, at time.Time, effect func() error) (bool, error) {
	fresh, err, _ := s.ProcessUplinkDetailed(reg, peer, m, operation, at, effect)
	return fresh, err
}

func (s *admittingRegistrations) ProcessUplinkDetailed(reg *server.Registration, peer server.Peer, m *server.Message, operation string, at time.Time, effect func() error) (bool, error, string) {
	return s.ProcessUplinkKeyed(reg, peer, m, operation, at, func(string) error { return effect() })
}

func (s *admittingRegistrations) ProcessUplinkKeyed(reg *server.Registration, peer server.Peer, m *server.Message, operation string, at time.Time, effect func(string) error) (bool, error, string) {
	if !peer.Identity().Secure() {
		if err := effect(""); err != nil {
			log.Printf("uplink effect failed: %v", err)
			return true, nil, "error"
		}
		return true, nil, "skipped"
	}
	done, err := s.hook.bindings.BeginReceiptEffect()
	if err != nil {
		return false, err, "error"
	}
	defer done()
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
	shard := int(key[0]) % len(s.uplinkLocks)
	lock := &s.uplinkLocks[shard]
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			// An existing receipt may have an earlier acceptance time. The lock
			// deadline has expired, so use a separate bounded persistence budget.
			gapCtx, gapCancel := context.WithTimeout(context.Background(), 5*time.Second)
			from := at.Add(-247 * time.Second)
			if min := time.Unix(0, -1<<63).UTC(); from.Before(min) {
				from = min
			}
			gapErr := s.hook.bindings.MarkPendingReceiptGap(gapCtx, "default", from, at, "receipt_lock_timeout")
			gapCancel()
			if gapErr != nil {
				return false, fmt.Errorf("admission: receipt lock timeout; cannot advance gap recovery: %w", gapErr), "error"
			}
			return false, err, "error"
		}
		if lock.TryLock() {
			break
		}
		timer := time.NewTimer(time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	defer lock.Unlock()
	fresh := true
	outcome := "recorded"
	process := func() error {
		seen, lookupErr := s.hook.bindings.HasUplink(ctx, "default", id, exchange, at)
		if lookupErr != nil {
			if err := s.hook.bindings.MarkPendingReceiptGap(ctx, "default", at, at, "receipt_lookup_failed"); err != nil {
				return fmt.Errorf("admission: cannot publish receipt lookup gap: %w", err)
			}
			if err := s.hook.bindings.RecordReceiptGap(ctx, "default", at, at, "receipt_lookup_failed"); err != nil {
				return fmt.Errorf("admission: cannot persist receipt lookup gap: %w", err)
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
		receiptKey := ""
		var accepted time.Time
		if exchange != "" && operation == "notify" {
			var err error
			accepted, err = s.pendingReceiptStore().PendingUplink(ctx, "default", id, exchange, at)
			if err != nil {
				return fmt.Errorf("admission: persist pending uplink receipt: %w", err)
			}
			receiptKey = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q/%q/%q/%d", "default", id, exchange, accepted.UnixNano()))))
		}
		if err := effect(receiptKey); err != nil {
			outcome = "error"
			log.Printf("uplink effect failed; receipt not recorded: %v", err)
			if gapErr := s.hook.bindings.MarkPendingReceiptGap(ctx, "default", at, at, "effect_failed"); gapErr != nil {
				return fmt.Errorf("admission: cannot publish effect failure gap: %w", gapErr)
			}
			return nil
		}
		if lookupErr == nil {
			var recorded bool
			if exchange != "" && operation == "notify" {
				recorded, lookupErr = s.hook.bindings.RecordCompletedUplinkBytes(ctx, "default", id, exchange, operation, at, accepted, len(m.Payload))
			} else {
				recorded, lookupErr = s.hook.bindings.RecordCompletedUplinkBytes(ctx, "default", id, exchange, operation, at, time.Time{}, len(m.Payload))
			}
			if lookupErr != nil {
				obs.Process.ReceiptPersistFailure()
				return fmt.Errorf("admission: cannot commit completed uplink receipt: %w", lookupErr)
			}
			if !recorded {
				outcome = "duplicate"
			}
			if exchange != "" && operation == "notify" {
				if err := s.pendingReceiptStore().CompletePendingUplink(ctx, "default", id, exchange, accepted); err != nil {
					return fmt.Errorf("admission: remove completed pending receipt: %w", err)
				}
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

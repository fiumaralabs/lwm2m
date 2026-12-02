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

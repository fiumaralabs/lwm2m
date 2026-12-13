package server

import (
	"log"
	"time"
)

// UplinkRecorder is optional: ordinary stores do not enable receipt accounting.
// A false result means an already durably accepted datagram retransmission.
// When used without an effect recorder, a receipt is recorded before the effect,
// so a failed effect may leave a receipt and suppress a retry. Implement
// ErrorAwareUplinkEffectRecorder to avoid this limitation.
type UplinkRecorder interface {
	RecordUplink(*Registration, Peer, *Message, string, time.Time) (bool, error)
}

// UplinkEffectRecorder is the original optional effect recorder contract.
// Its callback cannot report failure, so an implementation may record a receipt
// even when an effect fails. Implement ErrorAwareUplinkEffectRecorder to avoid it.
type UplinkEffectRecorder interface {
	ProcessUplink(*Registration, Peer, *Message, string, time.Time, func()) (bool, error)
}

// ErrorAwareUplinkEffectRecorder can leave a failed effect without a receipt.
// A crash after the effect and before its receipt can repeat the effect.
type ErrorAwareUplinkEffectRecorder interface {
	ProcessUplink(*Registration, Peer, *Message, string, time.Time, func() error) (bool, error)
}

// KeyedUplinkEffectRecorder supplies an optional key stable across retries.
type KeyedUplinkEffectRecorder interface {
	ProcessUplinkKeyed(*Registration, Peer, *Message, string, time.Time, func(string) error) (bool, error, string)
}

func (s *Server) hasUplinkEffectRecorder() bool {
	_, aware := s.store.(ErrorAwareUplinkEffectRecorder)
	_, legacy := s.store.(UplinkEffectRecorder)
	return aware || legacy
}

func (s *Server) processUplink(completion *UplinkCompletion, reg *Registration, peer Peer, m *Message, operation string, at time.Time, effect func(string) error) error {
	if r, ok := s.store.(KeyedUplinkEffectRecorder); ok {
		_, err, outcome := r.ProcessUplinkKeyed(reg, peer, m, operation, at, effect)
		setCompletion(completion, outcome)
		return err
	}
	legacyEffect := func() error { return effect("") }
	if s.hasUplinkEffectRecorder() {
		return s.completionProcess(completion, reg, peer, m, operation, at, legacyEffect)
	}
	fresh, err := s.recordUplink(reg, peer, m, operation, at)
	outcome := "recorded"
	if _, ok := s.store.(UplinkRecorder); !ok {
		outcome = "default_off"
	} else if !fresh {
		outcome = "duplicate"
	}
	if err != nil {
		outcome = "error"
	}
	setCompletion(completion, outcome)
	if err != nil {
		log.Printf("uplink receipt failed; applying effect: %v", err)
		return legacyEffect()
	}
	if fresh {
		return legacyEffect()
	}
	return nil
}

func (s *Server) recordUplink(reg *Registration, peer Peer, m *Message, operation string, at time.Time) (bool, error) {
	if recorder, ok := s.store.(UplinkRecorder); ok {
		return recorder.RecordUplink(reg, peer, m, operation, at)
	}
	return true, nil
}

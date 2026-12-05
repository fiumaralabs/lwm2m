package server

import "time"

// UplinkRecorder is optional: ordinary stores do not enable receipt accounting.
// A false result means an already durably accepted datagram retransmission.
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

func (s *Server) hasUplinkEffectRecorder() bool {
	_, aware := s.store.(ErrorAwareUplinkEffectRecorder)
	_, legacy := s.store.(UplinkEffectRecorder)
	return aware || legacy
}

func (s *Server) processUplink(reg *Registration, peer Peer, m *Message, operation string, effect func() error) error {
	if s.hasUplinkEffectRecorder() {
		_, err := s.runUplinkEffect(reg, peer, m, operation, s.cfg.Now(), effect)
		return err
	}
	fresh, err := s.recordUplink(reg, peer, m, operation)
	if err == nil && fresh {
		return effect()
	}
	return err
}

func (s *Server) recordUplink(reg *Registration, peer Peer, m *Message, operation string) (bool, error) {
	if recorder, ok := s.store.(UplinkRecorder); ok {
		return recorder.RecordUplink(reg, peer, m, operation, s.cfg.Now())
	}
	return true, nil
}

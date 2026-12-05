package server

import "time"

// UplinkRecorder is optional: ordinary stores do not enable receipt accounting.
// A false result means an already durably accepted datagram retransmission.
type UplinkRecorder interface {
	RecordUplink(*Registration, Peer, *Message, string, time.Time) (bool, error)
}

// UplinkEffectRecorder serializes duplicate exchanges and records only after effect returns.
// A crash after the effect and before its receipt can repeat the effect.
type UplinkEffectRecorder interface {
	ProcessUplink(*Registration, Peer, *Message, string, time.Time, func() error) (bool, error)
}

func (s *Server) processUplink(reg *Registration, peer Peer, m *Message, operation string, effect func() error) error {
	if recorder, ok := s.store.(UplinkEffectRecorder); ok {
		_, err := recorder.ProcessUplink(reg, peer, m, operation, s.cfg.Now(), effect)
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

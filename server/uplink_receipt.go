package server

import "time"

// UplinkRecorder is optional: ordinary stores do not enable receipt accounting.
// A false result means an already durably accepted datagram retransmission.
type UplinkRecorder interface {
	RecordUplink(*Registration, Peer, *Message, string, time.Time) (bool, error)
}

func (s *Server) recordUplink(reg *Registration, peer Peer, m *Message, operation string) (bool, error) {
	if recorder, ok := s.store.(UplinkRecorder); ok {
		return recorder.RecordUplink(reg, peer, m, operation, s.cfg.Now())
	}
	return true, nil
}

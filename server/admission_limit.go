package server

import "time"

// DefaultMaxConcurrentAdmissions is the default of
// Config.MaxConcurrentAdmissions. The 64 shared registration locks used to
// impose this limit by accident (#1010).
const DefaultMaxConcurrentAdmissions = 64

// maxAdmissionWait is how long a Register may wait for its turn. With the 30 s
// that lwm2md's admission takes at most, the answer is sent within
// MAX_TRANSMIT_WAIT (93 s, RFC 7252 §4.8.2), when a client may give up.
const maxAdmissionWait = 60 * time.Second

// acquireAdmission waits for one of the Config.MaxConcurrentAdmissions slots,
// first come, first served. ok is false when none came free within the limit,
// counted from arrived, or the server closed. A Register that is already past
// the limit gets none, even if one is free: its device may have given up. The
// caller gives the slot back with releaseAdmission.
func (s *Server) acquireAdmission(arrived time.Time) (waited, ok bool) {
	if time.Since(arrived) >= s.admissionWait {
		return false, false
	}
	select {
	case s.admissions <- struct{}{}:
		return false, true
	default:
	}
	timeout := time.NewTimer(time.Until(arrived.Add(s.admissionWait)))
	defer timeout.Stop()
	select {
	case s.admissions <- struct{}{}:
		return true, true
	case <-timeout.C:
	case <-s.stop:
	}
	return true, false
}

func (s *Server) releaseAdmission() { <-s.admissions }

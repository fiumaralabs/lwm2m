package server

import "sync"

// endpointLocks has one lock per endpoint with a registration change in
// progress, so a Register held up in Authorize, in the store or waiting for its
// turn (acquireAdmission) does not delay Updates and De-registers of other
// endpoints (#1010). An entry goes with its last user: the map is no larger
// than the number of requests being handled. The zero value is ready to use.
type endpointLocks struct {
	mu    sync.Mutex // protects locks and users; never held while waiting
	locks map[string]*endpointLock
}

type endpointLock struct {
	sync.Mutex
	users int // holder and waiters
}

// lock waits for the endpoint's lock and returns the function that releases it.
func (l *endpointLocks) lock(endpoint string) (unlock func()) {
	l.mu.Lock()
	e := l.locks[endpoint]
	if e == nil {
		if l.locks == nil {
			l.locks = make(map[string]*endpointLock)
		}
		e = &endpointLock{}
		l.locks[endpoint] = e
	}
	e.users++ // before waiting, so the holder does not remove the entry
	l.mu.Unlock()
	e.Lock()
	return func() {
		e.Unlock()
		l.mu.Lock()
		defer l.mu.Unlock()
		if e.users--; e.users == 0 {
			delete(l.locks, endpoint)
		}
	}
}

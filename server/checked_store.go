package server

// CheckedStore is optionally implemented by a Store that can fail, such as one
// backed by a remote database. The server prefers these methods, so a device
// request gets 5.03 and can be retried instead of a wrong "not registered".
//
// A storage failure returns an error wrapping ErrRegistrationUnavailable. A
// missing registration is not an error. The matching Store methods must not
// panic on failure: they report nothing found or nothing changed.
//
// Implement CheckedAdder or ContextCheckedAdder as well to report a failed Add.
type CheckedStore interface {
	ByIDChecked(id string) (*Registration, bool, error)
	ByEndpointChecked(ep string) (*Registration, bool, error)
	UpdateChecked(*Registration) (bool, error)
	RemoveChecked(id string) (*Registration, bool, error)
	AllChecked() ([]*Registration, error)
}

// Checked returns s as a CheckedStore. A store that does not implement the
// interface is adapted and never reports an error.
func Checked(s Store) CheckedStore {
	if c, ok := s.(CheckedStore); ok {
		return c
	}
	return infallibleStore{s}
}

type infallibleStore struct{ Store }

func (s infallibleStore) ByIDChecked(id string) (*Registration, bool, error) {
	r, ok := s.ByID(id)
	return r, ok, nil
}

func (s infallibleStore) ByEndpointChecked(ep string) (*Registration, bool, error) {
	r, ok := s.ByEndpoint(ep)
	return r, ok, nil
}

func (s infallibleStore) UpdateChecked(r *Registration) (bool, error) { return s.Update(r), nil }

func (s infallibleStore) RemoveChecked(id string) (*Registration, bool, error) {
	r, ok := s.Remove(id)
	return r, ok, nil
}

func (s infallibleStore) AllChecked() ([]*Registration, error) { return s.All(), nil }

// CheckedSecurityStore is optionally implemented by a SecurityStore whose
// lookups can fail. Without it a failed lookup is indistinguishable from an
// endpoint that has no credentials. Failures wrap ErrRegistrationUnavailable.
type CheckedSecurityStore interface {
	ByEndpointChecked(ep string) (SecurityInfo, bool, error)
	ByPSKIdentityChecked(identity string) (SecurityInfo, bool, error)
}

// CheckedSecurity returns s as a CheckedSecurityStore, adapting it if needed.
func CheckedSecurity(s SecurityStore) CheckedSecurityStore {
	if c, ok := s.(CheckedSecurityStore); ok {
		return c
	}
	return infallibleSecurity{s}
}

type infallibleSecurity struct{ SecurityStore }

func (s infallibleSecurity) ByEndpointChecked(ep string) (SecurityInfo, bool, error) {
	si, ok := s.ByEndpoint(ep)
	return si, ok, nil
}

func (s infallibleSecurity) ByPSKIdentityChecked(identity string) (SecurityInfo, bool, error) {
	si, ok := s.ByPSKIdentity(identity)
	return si, ok, nil
}

// registrations returns the store with its failures visible.
func (s *Server) registrations() CheckedStore { return Checked(s.store) }

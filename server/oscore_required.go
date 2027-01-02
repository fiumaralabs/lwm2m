package server

import (
	"github.com/fiumaralabs/lwm2m/internal/regparam"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// AddOSCORELookup tells the server how to find out whether an endpoint has an
// OSCORE credential, for RefuseUnprotected and for every message of a Peer that
// is not a CredentialPeer. An error without true means that it is not known,
// never that there is none. coap.Binding.EnableOSCORE adds its own lookup; with
// several, a credential in any of them counts.
func (s *Server) AddOSCORELookup(bound func(endpoint string) (bool, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oscoreLookups = append(s.oscoreLookups, bound)
}

// RefuseUnprotected checks a message that arrived on peer without OSCORE. A
// device with an OSCORE credential must use it on every binding, whatever else
// authenticated the peer. The result is 0 to go on, 4.01 to refuse the
// message, or 5.03 when a store cannot tell.
func (s *Server) RefuseUnprotected(peer Peer, m *Message) codes.Code {
	s.mu.Lock()
	enabled := len(s.oscoreLookups) != 0
	s.mu.Unlock()
	if !enabled {
		return 0
	}
	eps, err := s.messageEndpoints(peer, m)
	if err != nil {
		return codes.ServiceUnavailable
	}
	return s.oscoreRequired(eps...)
}

// oscoreRequired returns 4.01 if one of eps has an OSCORE credential, 5.03 if
// that cannot be told, and 0 otherwise.
func (s *Server) oscoreRequired(eps ...string) codes.Code {
	s.mu.Lock()
	lookups := s.oscoreLookups
	s.mu.Unlock()
	unknown := false
	for _, ep := range eps {
		for _, bound := range lookups {
			yes, err := bound(ep)
			if yes {
				return codes.Unauthorized
			}
			unknown = unknown || err != nil
		}
	}
	if unknown {
		return codes.ServiceUnavailable
	}
	return 0
}

// UnprotectedRequest is HandleUplink for a request that arrived without
// OSCORE, on a binding that does not check that itself: it answers what
// RefuseUnprotected refuses. HandleUplink checks again when it knows the
// registration, and after it stored one, so a credential that is added
// meanwhile counts too.
func (s *Server) UnprotectedRequest(peer Peer, m *Message) (*Message, func()) {
	if code := s.RefuseUnprotected(peer, m); code != 0 {
		return status(code), func() {}
	}
	return s.HandleUplink(peer, m)
}

// messageEndpoints returns the endpoints m acts for. It is empty when the core
// refuses or ignores m anyway.
func (s *Server) messageEndpoints(peer Peer, m *Message) ([]string, error) {
	if !m.isRequest() {
		if ob, ok := s.obs.get(m.Token); ok {
			return []string{ob.Endpoint}, nil
		}
		return nil, nil
	}
	seg := m.segments()
	switch {
	case len(seg) == 1 && seg[0] == "rd":
		q, err := regparam.SplitQuery(m.Query)
		if err != nil {
			return nil, nil
		}
		if ep := q["ep"]; ep != nil && *ep != "" {
			return []string{*ep}, nil
		}
		ep, ok, err := endpointFromIdentity(CheckedSecurity(s.security), peer.Identity())
		if err != nil || !ok {
			return nil, err
		}
		return []string{ep}, nil
	case len(seg) == 2 && seg[0] == "rd":
		reg, ok, err := s.registrations().ByIDChecked(seg[1])
		if err != nil || !ok {
			return nil, err
		}
		return []string{reg.Endpoint}, nil
	case len(seg) == 1 && seg[0] == "dp":
		// The core takes any registration of the peer, so all of them count.
		regs, err := s.registrations().AllChecked()
		if err != nil {
			return nil, err
		}
		var eps []string
		id := peer.Identity()
		for _, r := range regs {
			if r.peer == peer || r.Identity.Equal(id) {
				eps = append(eps, r.Endpoint)
			}
		}
		return eps, nil
	}
	return nil, nil
}

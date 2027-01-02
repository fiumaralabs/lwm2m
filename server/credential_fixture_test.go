package server

import "testing"

// putPSK stores the credential of a registration that a test adds directly:
// messages of a device are refused without it (#1080).
func putPSK(t *testing.T, s *Server, ep string, id Identity) {
	t.Helper()
	if err := s.Security().Put(SecurityInfo{Endpoint: ep, PSKIdentity: id.PSKIdentity, PSKKey: []byte("0123456789abcdef")}); err != nil {
		t.Fatal(err)
	}
}

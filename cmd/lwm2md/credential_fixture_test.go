package main

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
)

// putPSK stores the credential of a registration that a test adds directly:
// messages of a device are refused without it (#1080).
func putPSK(t *testing.T, s *server.Server, ep string, id server.Identity) {
	t.Helper()
	if err := s.Security().Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: id.PSKIdentity, PSKKey: []byte("0123456789abcdef")}); err != nil {
		t.Fatal(err)
	}
}

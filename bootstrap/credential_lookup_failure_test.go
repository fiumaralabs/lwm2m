package bootstrap

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// unreadableSecurity is a store that cannot look up the credential of an endpoint.
type unreadableSecurity struct{ server.SecurityStore }

func (unreadableSecurity) ByEndpoint(string) (server.SecurityInfo, bool) {
	return server.SecurityInfo{}, false
}

func (unreadableSecurity) ByEndpointChecked(string) (server.SecurityInfo, bool, error) {
	return server.SecurityInfo{}, false, server.ErrRegistrationUnavailable
}

func (s unreadableSecurity) ByPSKIdentityChecked(id string) (server.SecurityInfo, bool, error) {
	si, ok := s.ByPSKIdentity(id)
	return si, ok, nil
}

// A NoSec request is not served when the store cannot tell whether the
// endpoint has a credential (#1074).
func TestBootstrapRefusedWhenCredentialLookupFails(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Security = unreadableSecurity{c.Security} })
	h.put("ep1", c1("coaps://s.example.com", "ep1", "k"))
	c := h.client("ep1", testclient.Config{})
	if pr, err := c.PackRequest(h.ctx, []string{"ep=ep1"}, nil); err != nil || pr.Code != codes.InternalServerError {
		t.Errorf("Pack-Request: %v %v, want 5.00", pr, err)
	}
	r, err := c.BootstrapRequest(h.ctx, []string{"ep=ep1"})
	mustCode(t, r, err, codes.InternalServerError)
}

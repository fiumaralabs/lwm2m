package leshanapi

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

type downOSCORE struct{ store.OSCORECredentials }

func (downOSCORE) Get(string, string) (store.OSCORECredential, bool) {
	return store.OSCORECredential{}, false
}
func (downOSCORE) GetChecked(string, string) (store.OSCORECredential, bool, error) {
	return store.OSCORECredential{}, false, errors.New("store down")
}

type downSecurity struct{ server.SecurityStore }

func (downSecurity) ByEndpoint(string) (server.SecurityInfo, bool) {
	return server.SecurityInfo{}, false
}
func (downSecurity) ByEndpointChecked(string) (server.SecurityInfo, bool, error) {
	return server.SecurityInfo{}, false, server.ErrRegistrationUnavailable
}
func (downSecurity) ByPSKIdentityChecked(string) (server.SecurityInfo, bool, error) {
	return server.SecurityInfo{}, false, server.ErrRegistrationUnavailable
}

// A failed lookup does not mean that a device has no credential of the other
// kind, so nothing may change (#1039).
func TestSecurityLookupFailure(t *testing.T) {
	const tls = `{"endpoint":"pump","tls":{"mode":"psk","details":{"identity":"new","key":"30313233343536373839616263646566"}}}`
	const osc = `{"endpoint":"pump","oscore":{"rid":"02","sid":"01","msec":"30313233343536373839616263646566"}}`
	for _, tc := range []struct{ name, method, path, body string }{
		{"add TLS", "PUT", "/security/clients", tls},
		{"delete", "DELETE", "/security/clients/pump", ""},
		{"add OSCORE", "PUT", "/security/clients", osc},
	} {
		t.Run(tc.name, func(t *testing.T) {
			security := server.NewMemorySecurityStore()
			contexts := (&memory.Devices{}).OSCORECredentials()
			opts := Options{OSCORECredentials: contexts, OSCORETenant: "default"}
			var used server.SecurityStore = security
			if tc.body == osc {
				used = downSecurity{security}
			} else {
				opts.OSCORECredentials = downOSCORE{contexts}
				p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
				if _, err := contexts.Put("default", "pump", p); err != nil {
					t.Fatal(err)
				}
			}
			if tc.body != tls {
				if err := security.Put(server.SecurityInfo{Endpoint: "pump", PSKIdentity: "old", PSKKey: []byte("0123456789abcdef")}); err != nil {
					t.Fatal(err)
				}
			}
			w := httptest.NewRecorder()
			serveSecurity(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)), used, "", nil, nil, opts)
			if w.Code != 500 {
				t.Errorf("= %d %s, want 500", w.Code, w.Body)
			}
			if v, ok := security.ByEndpoint("pump"); ok != (tc.body != tls) || ok && v.PSKIdentity != "old" {
				t.Errorf("TLS credential = %q %v, want it unchanged", v.PSKIdentity, ok)
			}
			if _, ok := contexts.Get("default", "pump"); ok != (tc.body != osc) {
				t.Errorf("OSCORE credential present = %v, want it unchanged", ok)
			}
		})
	}
}

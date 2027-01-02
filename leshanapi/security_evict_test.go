package leshanapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
)

// A new or replaced credential ends the registration made without it (#1080).
func TestSecurityPutEvictsRegistration(t *testing.T) {
	for name, body := range map[string]string{
		"TLS":    `{"endpoint":"device","tls":{"mode":"psk","details":{"identity":"device","key":"30313233343536373839616263646566"}}}`,
		"OSCORE": `{"endpoint":"device","oscore":{"rid":"01","sid":"02","msec":"000102030405060708090a0b0c0d0e0f","aead":10,"hkdf":-10}}`,
	} {
		t.Run(name, func(t *testing.T) {
			api := New(Options{OSCORECredentials: oscoreFake{}, OSCORETenant: "default"})
			srv := server.New(server.Config{})
			defer srv.Close()
			api.Attach(srv)
			srv.Store().Add(&server.Registration{ID: "a", Endpoint: "device"})
			srv.Store().Add(&server.Registration{ID: "b", Endpoint: "other"})
			w := httptest.NewRecorder()
			api.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/security/clients", strings.NewReader(body)))
			if w.Code != http.StatusOK {
				t.Fatalf("PUT: %d %s", w.Code, w.Body)
			}
			if _, ok := srv.Store().ByEndpoint("device"); ok {
				t.Error("the registration is still there")
			}
			if _, ok := srv.Store().ByEndpoint("other"); !ok {
				t.Error("the registration of another device is gone")
			}
		})
	}
}

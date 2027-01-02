package http

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

// The HTTP binding of the Server has no OSCORE, so it refuses a device with
// an OSCORE credential, also one that a certificate names instead of ep. A
// failed lookup gives 503 (#1081).
func TestDeviceWithOSCORECredentialIsRefused(t *testing.T) {
	srv := server.New(server.Config{})
	defer srv.Close()
	if err := srv.Security().Put(server.SecurityInfo{Endpoint: "cert", X509: true}); err != nil {
		t.Fatal(err)
	}
	var credential, down bool
	coap.New(srv).EnableOSCORE().Lookup = func(_ []byte, ep string) (string, oscore.Params, bool, error) {
		if down {
			return "", oscore.Params{}, false, errors.New("store down")
		}
		p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte("srv"), RecipientID: []byte(ep)}
		return ep, p, credential && ep != "free", nil
	}
	b := New(srv, Config{})
	call := func(method, target, ct, body string, state *tls.ConnectionState) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", ct)
		r.TLS = state
		w := httptest.NewRecorder()
		b.ServeHTTP(w, r)
		if w.Code >= 400 && w.Body.Len() != 0 {
			t.Errorf("%s %s: %d with a body: %q", method, target, w.Code, w.Body)
		}
		return w
	}
	const link, register = "application/link-format", "/rd?lt=300&lwm2m=1.1"
	w := call("POST", register+"&ep=dev", link, "</3/0>", nil)
	if w.Code != nethttp.StatusCreated {
		t.Fatalf("Register without a credential: %d", w.Code)
	}
	loc := w.Header().Get("Location")
	leaf := &x509.Certificate{Raw: []byte("cert"), Subject: pkix.Name{CommonName: "cert"}}
	cert := &tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: [][]*x509.Certificate{{leaf}}}
	check := func(want int) {
		t.Helper()
		for _, r := range []struct {
			what, method, target, ct, body string
			state                          *tls.ConnectionState
		}{
			{"Register", "POST", register + "&ep=dev", link, "</3/0>", nil},
			{"Register without ep", "POST", register, link, "</3/0>", cert},
			{"Update", "POST", loc, link, "</3/0>", nil},
			{"Send", "POST", "/dp", "application/senml+json", `[{"n":"/3/0/9","v":80}]`, nil},
			{"De-register", "DELETE", loc, link, "", nil},
		} {
			if w := call(r.method, r.target, r.ct, r.body, r.state); w.Code != want {
				t.Errorf("%s = %d, want %d", r.what, w.Code, want)
			}
		}
	}
	down = true
	check(nethttp.StatusServiceUnavailable)
	down, credential = false, true
	check(nethttp.StatusUnauthorized)
	if w := call("POST", register+"&ep=free", link, "</3/0>", nil); w.Code != nethttp.StatusCreated {
		t.Errorf("Register of another device: %d", w.Code)
	}
}

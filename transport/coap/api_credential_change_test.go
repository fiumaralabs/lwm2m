package coap_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

const (
	oldKeyHex = "hex:30313233343536373839616263646566" // 0123456789abcdef
	newKeyHex = "hex:66656463626139383736353433323130"
	oscoreSet = `"oscore":{"masterSecret":"hex:0102030405060708090a0b0c0d0e0f10","senderId":"hex:01","recipientId":"hex:02"}`
)

func pskSet(key string) string { return `"psk":{"identity":"pump","key":"` + key + `"}` }

// apiDevices is a server whose credentials are changed through the v1 API.
type apiDevices struct {
	t          *testing.T
	srv        *server.Server
	api        http.Handler
	udp, dtls  string
	ctx        context.Context
	credential string
}

// newAPIDevices closes the sessions of changed PSKs, as lwm2md does, if revoke
// is set. The API cannot write PSK and OSCORE at once then.
func newAPIDevices(t *testing.T, revoke bool) *apiDevices {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "devices.db"))
	if err != nil {
		t.Fatal(err)
	}
	var b *coap.Binding
	var security server.SecurityStore = d.Security()
	if revoke {
		security = coap.NewRevokingSecurityStore(security, func(id string) { b.RevokePSKIdentity(id) })
	}
	s := server.New(server.Config{RequestTimeout: 5 * time.Second, Security: security})
	b = coap.New(s)
	live := b.EnableOSCORE()
	udp, err := b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dtls, err := b.ListenDTLS("127.0.0.1:0", coap.DTLSConfig{})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin\n", sha256.Sum256([]byte("lwm_test_secret")))))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(func() { cancel(); _ = b.Close(); _ = s.Close(); _ = d.Close() })
	return &apiDevices{t: t, srv: s, udp: udp.String(), dtls: dtls.String(), ctx: ctx, credential: "/v1/devices/pump/credentials",
		api: apiv1.New(apiv1.Options{Devices: d, OSCORECredentials: sqlite.OSCORECredentials(d), Keys: keys, Server: s,
			InvalidateOSCORE: func(ep string) { live.Remove(ep) }})}
}

func (a *apiDevices) request(method, path, body string, want int) {
	a.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer lwm_test_secret")
	w := httptest.NewRecorder()
	a.api.ServeHTTP(w, r)
	if w.Code != want {
		a.t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
	}
}

func (a *apiDevices) device(cfg testclient.Config) *testclient.Client {
	a.t.Helper()
	cfg.Endpoint = "pump"
	c := testclient.New(cfg)
	c.Set(lwm2m.MustParsePath("/3/0/9"), lwm2m.Integer(1))
	addr := a.udp
	if cfg.PSKIdentity != "" {
		addr = a.dtls
	}
	if err := c.Dial(addr); err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(func() { _ = c.Close() })
	return c
}

// Every way to give a device its first credential ends the registration that
// it made without one (#1080).
func TestAPIFirstCredentialEndsPlainRegistration(t *testing.T) {
	for name, add := range map[string]func(*apiDevices){
		"PSK":    func(a *apiDevices) { a.request("PUT", a.credential, "{"+pskSet(oldKeyHex)+"}", 201) },
		"OSCORE": func(a *apiDevices) { a.request("PUT", a.credential, "{"+oscoreSet+"}", 201) },
		"both":   func(a *apiDevices) { a.request("PUT", a.credential, "{"+pskSet(oldKeyHex)+","+oscoreSet+"}", 201) },
		"bootstrap with a generated PSK": func(a *apiDevices) {
			a.request("PUT", "/v1/devices/pump/bootstrap", `{"servers":[{"server":"self","shortServerId":1,"security":{"psk":{"generate":true}}}]}`, 200)
		},
		"device create": func(a *apiDevices) {
			a.request("DELETE", "/v1/devices/pump", "", 204)
			if r, err := a.device(testclient.Config{}).Register(a.ctx); err != nil || r.Code != codes.Created {
				a.t.Fatal(r, err)
			}
			a.request("POST", "/v1/devices", `{"endpoint":"pump","credentials":{`+pskSet(oldKeyHex)+`}}`, 201)
		},
		"device create with outcome": func(a *apiDevices) {
			a.request("DELETE", "/v1/devices/pump", "", 204)
			if r, err := a.device(testclient.Config{}).Register(a.ctx); err != nil || r.Code != codes.Created {
				a.t.Fatal(r, err)
			}
			a.request("PUT", "/v1/device-creates/op", `{"endpoint":"pump","credentials":{`+pskSet(oldKeyHex)+`}}`, 201)
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAPIDevices(t, name != "both")
			a.request("POST", "/v1/devices", `{"endpoint":"pump"}`, 201)
			if r, err := a.device(testclient.Config{}).Register(a.ctx); err != nil || r.Code != codes.Created {
				t.Fatal(r, err)
			}
			add(a)
			if _, ok := a.srv.Store().ByEndpoint("pump"); ok {
				t.Fatal("the registration without security is still there")
			}
		})
	}
}

// A DTLS session of an old PSK is refused, also when the same identity gets
// another key later.
func TestAPICredentialChangeEndsOldPSKSessions(t *testing.T) {
	for name, change := range map[string]func(*apiDevices){
		"PSK replaced": func(a *apiDevices) { a.request("PUT", a.credential, "{"+pskSet(newKeyHex)+"}", 200) },
		"deleted and added": func(a *apiDevices) {
			a.request("DELETE", a.credential, "", 204)
			a.request("PUT", a.credential, "{"+pskSet(newKeyHex)+"}", 201)
		},
		"device deleted and created": func(a *apiDevices) {
			a.request("DELETE", "/v1/devices/pump", "", 204)
			a.request("POST", "/v1/devices", `{"endpoint":"pump","credentials":{`+pskSet(newKeyHex)+`}}`, 201)
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAPIDevices(t, true)
			a.request("POST", "/v1/devices", `{"endpoint":"pump"}`, 201)
			a.request("PUT", a.credential, "{"+pskSet(oldKeyHex)+"}", 201)
			c := a.device(testclient.Config{PSKIdentity: "pump", PSKKey: []byte("0123456789abcdef")})
			if r, err := c.Register(a.ctx); err != nil || r.Code != codes.Created {
				t.Fatal(r, err)
			}
			change(a)
			ctx, cancel := context.WithTimeout(a.ctx, time.Second)
			defer cancel()
			r, err := c.Register(ctx)
			if err == nil && r.Code == codes.Created {
				t.Fatal("registered over a session of the old key")
			}
		})
	}
}

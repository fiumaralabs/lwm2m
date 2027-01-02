package apiv1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

var errDown = errors.New("store down")

// Each fake below finds nothing while down, and says why in its checked
// methods, like the durable stores.

type downOSCORE struct {
	store.OSCORECredentials
	down atomic.Bool
}

func (s *downOSCORE) Get(tenant, ep string) (store.OSCORECredential, bool) {
	c, ok, _ := s.GetChecked(tenant, ep)
	return c, ok
}

func (s *downOSCORE) GetChecked(tenant, ep string) (store.OSCORECredential, bool, error) {
	if s.down.Load() {
		return store.OSCORECredential{}, false, errDown
	}
	c, ok := s.OSCORECredentials.Get(tenant, ep)
	return c, ok, nil
}

func TestOSCORELookupFailure(t *testing.T) {
	keys := deviceKeys()
	e := keys.entries["test"]
	e.scopes += "credentials:write,"
	keys.entries["test"] = e
	devices := &memory.Devices{}
	contexts := &downOSCORE{OSCORECredentials: devices.OSCORECredentials()}
	srv := server.New(server.Config{})
	defer srv.Close()
	h := New(Options{Keys: keys, Devices: devices, Server: srv, OSCORECredentials: contexts})
	if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"pump"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
	if _, err := contexts.Put("default", "pump", p); err != nil {
		t.Fatal(err)
	}
	contexts.down.Store(true)
	for method, body := range map[string]string{"GET": "", "DELETE": "", "PUT": `{"psk":{"identity":"new","key":"hex:c47e19a2d6305b8f91e4720bac5d3f68"}}`} {
		if w := deviceRequest(h, method, "/v1/devices/pump/credentials", body); w.Code != 500 {
			t.Errorf("%s = %d %s, want 500", method, w.Code, w.Body)
		}
	}
	if _, ok := srv.Security().ByEndpoint("pump"); ok {
		t.Error("a PSK was added to a device with OSCORE")
	}
}

type downAnchors struct{ TrustAnchorStore }

func (downAnchors) List(string) []TrustAnchor              { return nil }
func (downAnchors) Get(string, string) (TrustAnchor, bool) { return TrustAnchor{}, false }
func (downAnchors) Replay(string, string) (TrustAnchorResult, bool) {
	return TrustAnchorResult{}, false
}
func (downAnchors) DeleteMatch(string, string, store.WebhookMatch) (bool, bool) {
	return true, false
}
func (downAnchors) ListChecked(string) ([]TrustAnchor, error) { return nil, errDown }
func (downAnchors) GetChecked(string, string) (TrustAnchor, bool, error) {
	return TrustAnchor{}, false, errDown
}
func (downAnchors) ReplayChecked(string, string) (TrustAnchorResult, bool, error) {
	return TrustAnchorResult{}, false, errDown
}
func (downAnchors) DeleteMatchChecked(string, string, store.WebhookMatch) (bool, bool, error) {
	return false, false, errDown
}

func TestTrustAnchorStoreFailure(t *testing.T) {
	keys := deviceKeys()
	e := keys.entries["test"]
	e.scopes += "credentials:write,"
	keys.entries["test"] = e
	h := Authenticate(keys, NewTrustAnchorHandler(downAnchors{NewMemoryTrustAnchorStore(0)}))
	for _, tc := range [][2]string{{"GET", "/v1/trust-anchors"}, {"GET", "/v1/trust-anchors/ta_1"}, {"DELETE", "/v1/trust-anchors/ta_1"}} {
		if w := deviceRequest(h, tc[0], tc[1], ""); w.Code != 500 {
			t.Errorf("%s %s = %d %s, want 500", tc[0], tc[1], w.Code, w.Body)
		}
	}
	if w := keyedRequest(h, "/v1/trust-anchors", `{"invalid":1}`); w.Code != 500 {
		t.Errorf("retried create = %d %s, want 500", w.Code, w.Body)
	}
}

type downWebhooks struct{ store.Webhooks }

func (downWebhooks) ReplayChecked(string, string, string) (store.Webhook, bool, error) {
	return store.Webhook{}, false, errDown
}

func TestWebhookReplayFailure(t *testing.T) {
	keys := deviceKeys()
	e := keys.entries["test"]
	e.scopes += "webhooks:write,admin,"
	keys.entries["test"] = e
	// New wraps the store for the delivery log; the failure must get through.
	h := New(Options{Keys: keys, Webhooks: downWebhooks{&memory.Webhooks{}}})
	if w := keyedRequest(h, "/v1/webhooks", `{"invalid":1}`); w.Code != 500 {
		t.Errorf("retried create = %d %s, want 500", w.Code, w.Body)
	}
}

type downObservations struct {
	memory.Observations
	createDown, getDown atomic.Bool
}

func (s *downObservations) Create(tenant string, v store.Observation) error {
	if s.createDown.Load() {
		return errDown
	}
	return s.Observations.Create(tenant, v)
}

func (s *downObservations) Get(tenant, id string) (store.Observation, error) {
	if s.getDown.Load() {
		return store.Observation{}, errDown
	}
	return s.Observations.Get(tenant, id)
}

// A profile apply tries again when its observations cannot be stored.
func TestProfileApplyObservationStoreFailure(t *testing.T) {
	profile := DeviceProfile{ID: "profile", Name: "pump", Observations: json.RawMessage(`[{"paths":["/3303/0/5700"]}]`)}
	for _, failing := range []string{"create", "get"} {
		t.Run(failing, func(t *testing.T) {
			jobs, _, _, _, runner := profileApplyFixture(t, profile)
			observations := &downObservations{}
			runner.Observations = observations
			if failing == "get" {
				profileApplyJob(t, jobs, "first") // leaves the observations behind
				profileApplyTicks(t, runner)
				observations.getDown.Store(true)
			} else {
				observations.createDown.Store(true)
			}
			profileApplyJob(t, jobs, "job")
			if err := tickUnrestricted(runner, context.Background()); !errors.Is(err, errDown) {
				t.Errorf("tick = %v, want the store failure", err)
			}
			for _, task := range jobs.ListTasks("tenant", "job", "") {
				if task.Status != "pending" {
					t.Errorf("task = %s %q, want pending", task.Status, task.Error)
				}
			}
			observations.createDown.Store(false)
			observations.getDown.Store(false)
			profileApplyTicks(t, runner)
			for _, task := range jobs.ListTasks("tenant", "job", "") {
				if task.Status != "succeeded" {
					t.Errorf("task after the outage = %s %q, want succeeded", task.Status, task.Error)
				}
			}
		})
	}
}

// A generated PSK replaces the old one only if the old registration can be
// removed with it.
func TestBootstrapPSKLookupFailure(t *testing.T) {
	keys := deviceKeys()
	e := keys.entries["test"]
	e.scopes += "bootstrap:write,"
	keys.entries["test"] = e
	m := server.NewMemorySecurityStore()
	sec := &outageSecurity{MemorySecurityStore: m, CheckedSecurityStore: server.CheckedSecurity(m)}
	srv := server.New(server.Config{Security: sec})
	defer srv.Close()
	configs := NewMemoryBootstrapConfigStore()
	h := New(Options{Keys: keys, Server: srv, BootstrapConfigs: configs})
	if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"pump"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	if err := m.Put(server.SecurityInfo{Endpoint: "pump", PSKIdentity: "old", PSKKey: []byte("0123456789abcdef")}); err != nil {
		t.Fatal(err)
	}
	sec.down.Store(true)
	w := deviceRequest(h, "PUT", "/v1/devices/pump/bootstrap", `{"servers":[{"server":"self","shortServerId":1,"security":{"psk":{"generate":true}}}]}`)
	if w.Code != 500 {
		t.Errorf("generate = %d %s, want 500", w.Code, w.Body)
	}
	if v, _ := m.ByEndpoint("pump"); v.PSKIdentity != "old" {
		t.Errorf("identity = %q, want the old one", v.PSKIdentity)
	}
	if _, ok, _ := configs.Get("default", "pump"); ok {
		t.Error("the bootstrap config was stored")
	}
}

func TestDeviceStatusLookupFailure(t *testing.T) {
	a := newLostCommitAPI(t)
	a.regs.down.Store(true)
	for _, path := range []string{"/v1/devices/pump", "/v1/devices", "/v1/devices?status=registered"} {
		if w := deviceRequest(a, "GET", path, ""); w.Code != 500 {
			t.Errorf("%s = %d %s, want 500", path, w.Code, w.Body)
		}
	}
	// A device that was created must not look as if it was not.
	if w := deviceRequest(a, "POST", "/v1/devices", `{"endpoint":"other"}`); w.Code != 201 {
		t.Errorf("create = %d %s, want 201", w.Code, w.Body)
	}
	a.regs.down.Store(false)
	if w := deviceRequest(a, "GET", "/v1/devices?status=registered", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"pump"`) {
		t.Errorf("after the outage = %d %s, want the device", w.Code, w.Body)
	}
}

func TestObservationRegistrationLookupFailure(t *testing.T) {
	regs := newOutageRegistrations()
	srv := server.New(server.Config{Store: regs})
	defer srv.Close()
	records := &memory.Observations{}
	d := NewObservationDelivery(srv, records, nil, nil, "default")
	v := store.Observation{Tenant: "default", ID: "obs_1", Device: "pump", Paths: []string{"/3/0/0"}, Persistent: true, Status: "pending"}
	regs.down.Store(true)
	// The caller can retry, so nothing may be left behind.
	if err := d.Create("default", v); !errors.Is(err, server.ErrRegistrationUnavailable) {
		t.Errorf("create = %v, want the store failure", err)
	}
	if _, err := records.Get("default", v.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("record = %v, want none", err)
	}
	// A device that registers brings its registration along.
	if err := records.Create("default", v); err != nil {
		t.Fatal(err)
	}
	d.HandleEvent(server.Registered{Registration: &server.Registration{ID: "r", Endpoint: "pump", LastUpdate: time.Now(), Lifetime: time.Hour}})
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if got, _ := records.Get("default", v.ID); got.Status != "pending" {
			break // tried; it fails here because the registration has no peer
		}
		if time.Now().After(deadline) {
			t.Fatal("the observation was not started")
		}
	}
}

func keyedRequest(h http.Handler, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer lwm_test_secret")
	r.Header.Set("Idempotency-Key", "key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

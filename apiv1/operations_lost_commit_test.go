package apiv1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

// lostCommits loses the answer of creates while lose is set. The operation
// shows up in the store when appear is called.
type lostCommits struct {
	*memory.Operations
	lose   atomic.Bool
	appear func()
}

func (s *lostCommits) Create(ctx context.Context, tenant string, o operations.Operation) error {
	if s.lose.Load() {
		s.appear = func() { _ = s.Operations.Create(context.Background(), tenant, o) }
		return fmt.Errorf("store: no answer: %w", context.DeadlineExceeded)
	}
	return s.Operations.Create(ctx, tenant, o)
}

// outageRegistrations cannot look up registrations while down is set.
type outageRegistrations struct {
	server.Store
	server.CheckedStore
	down atomic.Bool
}

func newOutageRegistrations() *outageRegistrations {
	st := server.NewMemoryStore()
	return &outageRegistrations{Store: st, CheckedStore: server.Checked(st)}
}

func (s *outageRegistrations) ByEndpointChecked(ep string) (*server.Registration, bool, error) {
	if s.down.Load() {
		return nil, false, fmt.Errorf("lookup: %w", server.ErrRegistrationUnavailable)
	}
	return s.CheckedStore.ByEndpointChecked(ep)
}

func (s *outageRegistrations) ByEndpoint(ep string) (*server.Registration, bool) {
	r, ok, _ := s.ByEndpointChecked(ep)
	return r, ok
}

type lostCommitAPI struct {
	http.Handler
	st     *lostCommits
	regs   *outageRegistrations
	runner *JobRunner
	client *testclient.Client
}

func newLostCommitAPI(t *testing.T) *lostCommitAPI {
	t.Helper()
	keys := deviceKeys()
	e := keys.entries["test"]
	e.scopes += "operations:write,jobs:write,"
	keys.entries["test"] = e
	a := &lostCommitAPI{st: &lostCommits{Operations: memory.NewOperations()}, regs: newOutageRegistrations()}
	var executor *operations.Executor
	srv := server.New(server.Config{Store: a.regs, OnEvent: func(ev server.Event) { executor.HandleEvent(ev) }})
	t.Cleanup(func() { srv.Close() })
	executor = operations.NewExecutor(srv, a.st, operations.ExecutorOptions{})
	t.Cleanup(func() { executor.Close() })
	b := coap.New(srv)
	t.Cleanup(func() { b.Close() })
	addr, err := b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	profiles := NewMemoryDeviceProfileStore()
	if err := profiles.Create("default", DeviceProfile{ID: "dp", Name: "pump"}); err != nil {
		t.Fatal(err)
	}
	jobs := NewMemoryJobStore()
	a.runner = &JobRunner{Jobs: jobs, Operations: a.st, Executor: executor}
	a.Handler = New(Options{Keys: keys, Server: srv, Executor: executor, Jobs: jobs, JobRunner: a.runner, DeviceProfiles: profiles})
	if w := deviceRequest(a, "POST", "/v1/devices", `{"endpoint":"pump","profile":"dp"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	a.client = testclient.New(testclient.Config{Endpoint: "pump", Version: "1.1"})
	t.Cleanup(func() { a.client.Close() })
	a.client.AddObject(3)
	if err := a.client.Dial(addr.String()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.client.Register(ctx); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *lostCommitAPI) post(path, key, body string) *httptest.ResponseRecorder {
	return profileWriteRequest(a, "POST", path, body, "lwm_test_secret", key)
}

func (a *lostCommitAPI) ends(t *testing.T, id string, want operations.Status) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		o, err := a.st.Get(context.Background(), "default", id)
		if err == nil && o.Status == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("operation = %+v, %v; want %s", o, err, want)
		}
	}
}

// A retry that finds the operation of a create without an answer must also
// get it sent, once, however late it was stored.
func TestOperationReplayAfterLostCommitIsSent(t *testing.T) {
	a := newLostCommitAPI(t)
	const path, body = "/v1/devices/pump/operations", `{"type":"execute","path":"/3/0/4"}`
	a.st.lose.Store(true)
	if w := a.post(path, "key", body); w.Code != 500 {
		t.Fatalf("create = %d %s, want 500", w.Code, w.Body)
	}
	a.st.lose.Store(false)
	// By now the executor looks for it only once in a while.
	time.Sleep(900 * time.Millisecond)
	a.st.appear()
	var ids []string
	for range 3 {
		w := a.post(path, "key", body)
		var o operations.Operation
		if err := json.Unmarshal(w.Body.Bytes(), &o); err != nil || w.Code != 202 {
			t.Fatalf("retry = %d %s, want 202", w.Code, w.Body)
		}
		if o.Status == operations.Queued {
			t.Errorf("a retry left the operation queued: %s", w.Body)
		}
		ids = append(ids, o.ID)
	}
	if ids[0] != ids[1] || ids[1] != ids[2] {
		t.Errorf("IDs = %v, want one", ids)
	}
	a.ends(t, ids[0], operations.Succeeded)
	if got := len(a.client.Executed()); got != 1 {
		t.Errorf("executed %d times, want 1", got)
	}
}

// A store failure is not an answer about the request, so it is no 4xx and
// does not stay with the key.
func TestStoreFailureIsNotAClientError(t *testing.T) {
	for _, tc := range []struct{ name, path, body string }{
		{"composite write", "/v1/devices/pump/operations", `{"type":"write","format":"senml-cbor","values":[{"path":"/3/0/14","type":"string","value":"+01:00"}]}`},
		{"reject", "/v1/devices/pump/operations", `{"type":"execute","path":"/3/0/4","whenOffline":"reject"}`},
		{"profile apply", "/v1/device-profiles/dp/apply", `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newLostCommitAPI(t)
			a.regs.down.Store(true)
			if w := a.post(tc.path, "key", tc.body); w.Code != 500 {
				t.Errorf("during the outage = %d %s, want 500", w.Code, w.Body)
			}
			a.regs.down.Store(false)
			if w := a.post(tc.path, "key", tc.body); w.Code != 202 {
				t.Errorf("retry = %d %s, want 202", w.Code, w.Body)
			}
		})
	}
	a := newLostCommitAPI(t)
	a.regs.down.Store(true)
	for _, path := range []string{"/v1/devices/pump/registration", "/v1/devices/pump/model"} {
		if w := deviceRequest(a, "GET", path, ""); w.Code != 500 {
			t.Errorf("GET %s = %d %s, want 500", path, w.Code, w.Body)
		}
	}
}

// Jobs submit the same way: a store failure must neither fail the task nor
// leave its operation unsent.
func TestJobOperationAfterStoreFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(*lostCommitAPI, bool)
	}{
		{"create", func(a *lostCommitAPI, on bool) {
			a.st.lose.Store(on)
			if !on {
				a.st.appear()
			}
		}},
		{"registration lookup", func(a *lostCommitAPI, on bool) { a.regs.down.Store(on) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newLostCommitAPI(t)
			job := Job{ID: "job", CreatedAt: time.Now(), Target: JobTarget{Devices: []string{"pump"}}, Action: JobAction{Operation: []byte(`{"type":"execute","path":"/3/0/4","whenOffline":"reject"}`)}, Rollout: JobRollout{MaxConcurrent: 1}, TTLSeconds: 60}
			if err := a.runner.Jobs.Create("default", job); err != nil {
				t.Fatal(err)
			}
			if _, err := a.runner.Jobs.StartJob("default", "job", []string{"pump"}, time.Now()); err != nil {
				t.Fatal(err)
			}
			tc.fail(a, true)
			if err := a.runner.Tick(context.Background()); err == nil {
				t.Error("the runner did not report the store failure")
			}
			if task := a.runner.Jobs.ListTasks("default", "job", "")[0]; task.Status != "pending" {
				t.Fatalf("task = %+v, want pending", task)
			}
			tc.fail(a, false)
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if err := a.runner.Tick(context.Background()); err != nil {
					t.Fatal(err)
				}
				task := a.runner.Jobs.ListTasks("default", "job", "")[0]
				if task.Status == "succeeded" {
					break
				}
				if task.Status == "failed" || time.Now().After(deadline) {
					t.Fatalf("task = %+v, want succeeded", task)
				}
			}
			if got := len(a.client.Executed()); got != 1 {
				t.Errorf("executed %d times, want 1", got)
			}
		})
	}
}

type outageSecurity struct {
	*server.MemorySecurityStore
	server.CheckedSecurityStore
	down atomic.Bool
}

func (s *outageSecurity) ByEndpointChecked(ep string) (server.SecurityInfo, bool, error) {
	if s.down.Load() {
		return server.SecurityInfo{}, false, server.ErrRegistrationUnavailable
	}
	return s.CheckedSecurityStore.ByEndpointChecked(ep)
}

func (s *outageSecurity) ByEndpoint(ep string) (server.SecurityInfo, bool) {
	v, ok, _ := s.ByEndpointChecked(ep)
	return v, ok
}

// A failed lookup does not mean that a device has no credential. Replacing it
// then would leave the session of the old one alive.
func TestCredentialLookupFailure(t *testing.T) {
	keys := deviceKeys()
	e := keys.entries["test"]
	e.scopes += "credentials:write,"
	keys.entries["test"] = e
	m := server.NewMemorySecurityStore()
	sec := &outageSecurity{MemorySecurityStore: m, CheckedSecurityStore: server.CheckedSecurity(m)}
	srv := server.New(server.Config{Security: sec})
	defer srv.Close()
	h := New(Options{Keys: keys, Server: srv})
	if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"pump"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	const path = "/v1/devices/pump/credentials"
	if w := deviceRequest(h, "PUT", path, `{"psk":{"identity":"old","key":"hex:8f3a1c5e7b2d4096a1f3c8e65d07b94c"}}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	sec.down.Store(true)
	for method, body := range map[string]string{"GET": "", "PUT": `{"psk":{"identity":"new","key":"hex:c47e19a2d6305b8f91e4720bac5d3f68"}}`} {
		if w := deviceRequest(h, method, path, body); w.Code != 500 {
			t.Errorf("%s = %d %s, want 500", method, w.Code, w.Body)
		}
	}
	sec.down.Store(false)
	if v, _ := sec.ByEndpoint("pump"); v.PSKIdentity != "old" {
		t.Errorf("identity = %q, want the old one", v.PSKIdentity)
	}
}

type brokenKeys struct{ memory.APIKeys }

func (*brokenKeys) Get(string) (store.APIKey, error) { return store.APIKey{}, errors.New("no answer") }

// A key that cannot be looked up is not a wrong key.
func TestKeyStoreFailureIsNotUnauthorized(t *testing.T) {
	h := New(Options{Keys: Keys{entries: map[string]credential{}}.WithStore(&brokenKeys{})})
	if w := deviceRequest(h, "GET", "/v1/devices", ""); w.Code != 503 || !strings.Contains(w.Body.String(), "unavailable") {
		t.Errorf("= %d %s, want 503", w.Code, w.Body)
	}
}

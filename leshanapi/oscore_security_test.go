package leshanapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

type oscoreFake map[string]store.OSCORECredential

func (s oscoreFake) Get(tenant, ep string) (store.OSCORECredential, bool) {
	c, ok := s[tenant+"/"+ep]
	return c, ok
}
func (s oscoreFake) Put(tenant, ep string, p oscore.Params) (bool, error) {
	_, ok := s.Get(tenant, ep)
	s[tenant+"/"+ep] = store.OSCORECredential{Params: p}
	return ok, nil
}
func (s oscoreFake) Delete(tenant, ep string) bool {
	_, ok := s.Get(tenant, ep)
	delete(s, tenant+"/"+ep)
	return ok
}
func (s oscoreFake) All() []store.OSCORECredentialRecord {
	var out []store.OSCORECredentialRecord
	for k, v := range s {
		parts := strings.SplitN(k, "/", 2)
		out = append(out, store.OSCORECredentialRecord{Tenant: parts[0], Endpoint: parts[1], Credential: v})
	}
	return out
}

type pausedOSCOREList struct {
	*memory.OSCORECredentials
	entered chan struct{}
	resume  chan struct{}
}

func (s *pausedOSCOREList) All() []store.OSCORECredentialRecord {
	close(s.entered)
	<-s.resume
	return s.OSCORECredentials.All()
}

func TestSecurityGETCoherentDuringKindChange(t *testing.T) {
	credentials := &pausedOSCOREList{OSCORECredentials: &memory.OSCORECredentials{}, entered: make(chan struct{}), resume: make(chan struct{})}
	api := New(Options{OSCORECredentials: credentials, OSCORETenant: "default"})
	srv := server.New(server.Config{})
	defer srv.Close()
	api.Attach(srv)
	const path = "/api/security/clients"
	call := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	if w := call(http.MethodPut, path, `{"endpoint":"device","tls":{"mode":"psk","details":{"identity":"device","key":"0102"}}}`); w.Code != http.StatusOK {
		t.Fatalf("initial PUT: %d %s", w.Code, w.Body)
	}
	getDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { getDone <- call(http.MethodGet, path, "") }()
	<-credentials.entered
	mutationDone := make(chan []int, 1)
	go func() {
		del := call(http.MethodDelete, path+"/device", "")
		put := call(http.MethodPut, path, `{"endpoint":"device","oscore":{"rid":"01","sid":"02","msec":"000102030405060708090a0b0c0d0e0f","aead":10,"hkdf":-10}}`)
		mutationDone <- []int{del.Code, put.Code}
	}()
	var statuses []int
	select {
	case statuses = <-mutationDone:
	case <-time.After(200 * time.Millisecond):
	}
	close(credentials.resume)
	w := <-getDone
	if statuses == nil {
		statuses = <-mutationDone
	}
	if !reflect.DeepEqual(statuses, []int{http.StatusOK, http.StatusOK}) {
		t.Fatalf("DELETE and PUT statuses: %v", statuses)
	}
	var records []map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &records); err != nil || len(records) != 1 {
		t.Fatalf("GET: %s (%v)", w.Body, err)
	}
	if _, tls := records[0]["tls"]; !tls || len(records[0]["oscore"]) != 0 {
		t.Fatalf("GET returned an incoherent TLS snapshot: %s", w.Body)
	}
}

type stalledResponse struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	resume  chan struct{}
}

func (w *stalledResponse) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.resume
	return w.ResponseRecorder.Write(p)
}

type stalledHeader struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	resume  chan struct{}
}

func (w *stalledHeader) WriteHeader(code int) {
	close(w.entered)
	<-w.resume
	w.ResponseRecorder.WriteHeader(code)
}

func TestStalledSecurityPUTResponseDoesNotBlockDelete(t *testing.T) {
	for _, body := range []string{
		`{"endpoint":"device","tls":{"mode":"psk","details":{"identity":"device","key":"0102"}}}`,
		`{"endpoint":"device","oscore":{"rid":"01","sid":"02","msec":"000102030405060708090a0b0c0d0e0f","aead":10,"hkdf":-10}}`,
	} {
		t.Run(body, func(t *testing.T) {
			credentials := &memory.OSCORECredentials{}
			api := New(Options{OSCORECredentials: credentials, OSCORETenant: "default"})
			srv := server.New(server.Config{})
			defer srv.Close()
			api.Attach(srv)
			const path = "/api/security/clients"
			w := &stalledHeader{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
			putDone := make(chan struct{})
			go func() {
				defer close(putDone)
				api.ServeHTTP(w, httptest.NewRequest(http.MethodPut, path, strings.NewReader(body)))
			}()
			<-w.entered
			deleteDone := make(chan int, 1)
			go func() {
				del := httptest.NewRecorder()
				api.ServeHTTP(del, httptest.NewRequest(http.MethodDelete, path+"/device", nil))
				deleteDone <- del.Code
			}()
			completed := false
			select {
			case code := <-deleteDone:
				completed = true
				if code != http.StatusOK {
					t.Errorf("DELETE: %d", code)
				}
				_, tls := srv.Security().ByEndpoint("device")
				_, oscore := credentials.Get("default", "device")
				if tls || oscore {
					t.Error("DELETE did not revoke credential")
				}
			case <-time.After(time.Second):
				t.Error("stalled PUT response blocked DELETE")
			}
			close(w.resume)
			<-putDone
			if !completed {
				<-deleteDone
			}
			if w.Code != http.StatusOK {
				t.Errorf("PUT: %d", w.Code)
			}
		})
	}
}

func TestStalledSecurityGETDoesNotBlockDelete(t *testing.T) {
	api := New(Options{OSCORECredentials: &memory.OSCORECredentials{}, OSCORETenant: "default"})
	srv := server.New(server.Config{})
	defer srv.Close()
	api.Attach(srv)
	const path = "/api/security/clients"
	w := &stalledResponse{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), resume: make(chan struct{})}
	getDone := make(chan struct{})
	go func() {
		api.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		close(getDone)
	}()
	<-w.entered
	deleteDone := make(chan int, 1)
	go func() {
		response := httptest.NewRecorder()
		api.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, path+"/device", nil))
		deleteDone <- response.Code
	}()
	select {
	case code := <-deleteDone:
		if code != http.StatusOK {
			t.Errorf("DELETE: %d", code)
		}
	case <-time.After(time.Second):
		t.Error("stalled GET response blocked DELETE")
	}
	close(w.resume)
	<-getDone
}

func TestOSCORESecurityLifecycle(t *testing.T) {
	credentials := oscoreFake{}
	var invalidated []string
	opts := Options{OSCORECredentials: credentials, OSCORETenant: "default", InvalidateOSCORE: func(ep string) { invalidated = append(invalidated, ep) }}
	api := New(opts)
	srv := server.New(server.Config{})
	defer srv.Close()
	api.Attach(srv)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	body := `{"endpoint":"device","oscore":{"rid":"01","sid":"02","msec":"000102030405060708090a0b0c0d0e0f","aead":10,"hkdf":-10}}`
	w := call(http.MethodPut, "/api/security/clients", body)
	if w.Code != 200 {
		t.Fatalf("PUT: %d %s", w.Code, w.Body.String())
	}
	c, ok := credentials.Get("default", "device")
	if !ok || len(c.Params.MasterSecret) != 16 || c.Params.RecipientID[0] != 1 || c.Params.SenderID[0] != 2 {
		t.Fatalf("stored: %+v %v", c, ok)
	}
	if !reflect.DeepEqual(invalidated, []string{"device"}) {
		t.Fatalf("PUT invalidation: %v", invalidated)
	}
	credentials["other/hidden"] = c
	w = call(http.MethodGet, "/api/security/clients", "")
	var got []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 1 {
		t.Fatalf("GET: %s %v", w.Body.String(), err)
	}
	var want map[string]any
	_ = json.Unmarshal([]byte(body), &want)
	if !reflect.DeepEqual(got[0], want) {
		t.Fatalf("GET got %#v want %#v", got[0], want)
	}
	invalidated = nil
	w = call(http.MethodDelete, "/api/security/clients/device", "")
	if w.Code != 200 {
		t.Fatalf("DELETE: %d", w.Code)
	}
	if _, ok = credentials.Get("default", "device"); ok || !reflect.DeepEqual(invalidated, []string{"device"}) {
		t.Fatalf("delete: exists=%v invalidated=%v", ok, invalidated)
	}
}

func TestSecurityKindChangeRequiresDelete(t *testing.T) {
	const tls = `{"endpoint":"device","tls":{"mode":"psk","details":{"identity":"device","key":"0102"}}}`
	const osc = `{"endpoint":"device","oscore":{"rid":"01","sid":"02","msec":"000102030405060708090a0b0c0d0e0f","aead":10,"hkdf":-10}}`
	for _, tc := range []struct{ name, first, second string }{
		{"TLS to OSCORE", tls, osc}, {"OSCORE to TLS", osc, tls},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credentials := oscoreFake{}
			api := New(Options{OSCORECredentials: credentials, OSCORETenant: "default"})
			srv := server.New(server.Config{})
			defer srv.Close()
			api.Attach(srv)
			call := func(method, path, body string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				api.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
				return w
			}
			path := "/api/security/clients"
			if w := call(http.MethodPut, path, tc.first); w.Code != http.StatusOK {
				t.Fatalf("initial PUT: %d %s", w.Code, w.Body)
			}
			if w := call(http.MethodPut, path, tc.second); w.Code != http.StatusConflict {
				t.Fatalf("cross-kind PUT: %d %s", w.Code, w.Body)
			}
			w := call(http.MethodGet, path, "")
			var records []json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &records); err != nil || len(records) != 1 {
				t.Fatalf("GET: %s (%v)", w.Body, err)
			}
			if w := call(http.MethodPut, path, string(records[0])); w.Code != http.StatusOK {
				t.Fatalf("round-trip PUT: %d %s", w.Code, w.Body)
			}
			if w := call(http.MethodDelete, path+"/device", ""); w.Code != http.StatusOK {
				t.Fatalf("DELETE: %d %s", w.Code, w.Body)
			}
			if w := call(http.MethodPut, path, tc.second); w.Code != http.StatusOK {
				t.Fatalf("PUT after DELETE: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestConcurrentSecurityKindPUTs(t *testing.T) {
	credentials := &memory.OSCORECredentials{}
	api := New(Options{OSCORECredentials: credentials, OSCORETenant: "default"})
	srv := server.New(server.Config{})
	defer srv.Close()
	api.Attach(srv)
	bodies := []string{
		`{"endpoint":"device","tls":{"mode":"psk","details":{"identity":"device","key":"0102"}}}`,
		`{"endpoint":"device","oscore":{"rid":"01","sid":"02","msec":"000102030405060708090a0b0c0d0e0f","aead":10,"hkdf":-10}}`,
	}
	start := make(chan struct{})
	results := make(chan int, 2)
	var wg sync.WaitGroup
	for _, body := range bodies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			w := httptest.NewRecorder()
			api.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/security/clients", strings.NewReader(body)))
			results <- w.Code
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	counts := map[int]int{}
	for code := range results {
		counts[code]++
	}
	if counts[http.StatusOK] != 1 || counts[http.StatusConflict] != 1 {
		t.Fatalf("concurrent PUT statuses: %v", counts)
	}
	_, tlsExists := srv.Security().ByEndpoint("device")
	_, oscoreExists := credentials.Get("default", "device")
	if tlsExists == oscoreExists {
		t.Fatalf("TLS exists=%v, OSCORE exists=%v", tlsExists, oscoreExists)
	}
}

func TestStalledSecurityPUTDoesNotBlockDelete(t *testing.T) {
	api := New(Options{OSCORECredentials: &memory.OSCORECredentials{}, OSCORETenant: "default"})
	srv := server.New(server.Config{})
	defer srv.Close()
	api.Attach(srv)
	const path = "/api/security/clients"
	w := httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"endpoint":"device","tls":{"mode":"psk","details":{"identity":"device","key":"0102"}}}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("initial PUT: %d %s", w.Code, w.Body)
	}

	reader, writer := io.Pipe()
	putDone := make(chan struct{})
	go func() {
		defer close(putDone)
		api.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, path, reader))
	}()
	// The write completes only after the handler has started reading the body.
	if _, err := writer.Write([]byte(`{"endpoint":`)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		writer.Close()
		<-putDone
	}()
	deleteDone := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, path+"/device", nil))
		deleteDone <- w.Code
	}()
	select {
	case code := <-deleteDone:
		if code != http.StatusOK {
			t.Fatalf("DELETE: %d", code)
		}
		if _, exists := srv.Security().ByEndpoint("device"); exists {
			t.Fatal("DELETE did not revoke credential")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DELETE blocked by stalled PUT body")
	}
}

func TestOSCORESecurityRejections(t *testing.T) {
	body := `{"endpoint":"device","oscore":{"rid":"01","sid":"02","msec":"000102030405060708090a0b0c0d0e0f"}}`
	credentials := oscoreFake{}
	for _, tc := range []struct {
		name          string
		opts          Options
		body, message string
	}{
		{"nil store", Options{}, body, "Invalid security info content"},
		{"mixed", Options{OSCORECredentials: credentials}, `{"endpoint":"device","tls":{"mode":"x509"},"oscore":{"rid":"01"}}`, "mixed TLS and OSCORE"},
		{"invalid hex", Options{OSCORECredentials: credentials}, strings.Replace(body, `"rid":"01"`, `"rid":"zz"`, 1), "Invalid OSCORE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := New(tc.opts)
			srv := server.New(server.Config{})
			defer srv.Close()
			api.Attach(srv)
			w := httptest.NewRecorder()
			api.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/security/clients", strings.NewReader(tc.body)))
			if w.Code != 400 || !strings.Contains(w.Body.String(), tc.message) {
				t.Fatalf("got %d %q", w.Code, w.Body.String())
			}
			if len(credentials) != 0 {
				t.Fatal("rejected request mutated store")
			}
		})
	}
}

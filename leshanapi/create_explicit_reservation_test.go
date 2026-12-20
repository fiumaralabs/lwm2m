package leshanapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

const explicitCreate = `{"id":1,"kind":"instance","resources":[{"id":0,"kind":"multipleResource","type":"STRING","values":{"0":"test"}}]}`
const implicitCreate = `{"kind":"instance","resources":[{"id":0,"kind":"multipleResource","type":"STRING","values":{"0":"test"}}]}`

func assertNoCreates(t *testing.T, a *API) {
	t.Helper()
	a.createMu.Lock()
	defer a.createMu.Unlock()
	if len(a.creates) != 0 {
		t.Fatalf("reservations remain: %v", a.creates)
	}
}

func TestExplicitCreateReservesInFlight(t *testing.T) {
	e := newEnv(t, nil)
	device := e.device(testclient.Config{Endpoint: "ep"})
	entered, release := make(chan struct{}), make(chan struct{})
	device.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Code == codes.POST && r.Path == "/16" {
			close(entered)
			<-release
			return codes.BadRequest, nil, nil, true
		}
		return 0, nil, nil, false
	})
	done := make(chan int, 1)
	go func() {
		code, _ := e.raw(http.MethodPost, "/clients/ep/16", explicitCreate)
		done <- code
	}()
	defer func() { close(release); <-done }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first create did not reach device")
	}
	reg, _ := e.srv.Store().ByEndpoint("ep")
	r := httptest.NewRequest(http.MethodPost, "/api/clients/ep/16", strings.NewReader(implicitCreate))
	r.Header.Set("Content-Type", "application/json")
	c, err := e.api.create(e.srv, reg, r, []string{"16"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.cleanup()
	var response responseJSON
	if err := c.render(&server.Response{}, &response); err != nil {
		t.Fatal(err)
	}
	if response.Location != "/16/2" {
		t.Fatalf("ID-less create chose %s; want /16/2 while explicit ID 1 is in flight", response.Location)
	}
	// A duplicate is rejected with Leshan's existing HTTP 400 client-error shape.
	w := httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodPost, "/api/clients/ep/16", strings.NewReader(explicitCreate))
	r.Header.Set("Content-Type", "application/json")
	e.api.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || !strings.HasPrefix(w.Body.String(), "Invalid request:") {
		t.Fatalf("duplicate response = %d %q, want 400 Invalid request", w.Code, w.Body.String())
	}
	if got := len(device.Requests()); got != 1 {
		t.Fatalf("device received %d requests, want exactly one", got)
	}
}

func TestExplicitCreateReleasesReservations(t *testing.T) {
	for _, tc := range []struct {
		name       string
		payload    string
		deviceCode codes.Code
	}{
		{"success", explicitCreate, codes.Created},
		{"device error", explicitCreate, codes.BadRequest},
		{"validation error", `{"id":1,"kind":"instance","resources":[{"kind":"singleResource","type":"STRING","value":"test"}]}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, nil)
			device := e.device(testclient.Config{Endpoint: "ep"})
			if tc.deviceCode != 0 {
				device.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
					return tc.deviceCode, nil, nil, true
				})
			}
			code, _ := e.raw(http.MethodPost, "/clients/ep/16", tc.payload)
			if tc.deviceCode == 0 && code != http.StatusBadRequest {
				t.Fatalf("validation status = %d, want 400", code)
			}
			if tc.deviceCode != 0 && code != http.StatusOK {
				t.Fatalf("device response status = %d, want 200", code)
			}
			assertNoCreates(t, e.api)
		})
	}
}

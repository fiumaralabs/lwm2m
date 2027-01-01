package apiv1

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store/memory"
)

// slowReplayDevices runs a create only after release is closed.
type slowReplayDevices struct {
	*memory.Devices
	started, release chan struct{}
}

func (s *slowReplayDevices) ReplayDeviceCreate(ctx context.Context, tenant, key string, run func() (int, http.Header, []byte)) (int, http.Header, []byte, error) {
	return s.Devices.ReplayDeviceCreate(ctx, tenant, key, func() (int, http.Header, []byte) {
		close(s.started)
		<-s.release
		return run()
	})
}

func TestDeviceCreateReplayCancelledRetry(t *testing.T) {
	d := &slowReplayDevices{&memory.Devices{}, make(chan struct{}), make(chan struct{})}
	h := New(Options{Keys: deviceKeys(), Devices: d})
	request := func(body io.Reader) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/devices", body)
		r.Header.Set("Authorization", "Bearer lwm_test_secret")
		r.Header.Set("Idempotency-Key", "cancel-retry")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- request(strings.NewReader(`{"endpoint":"original"}`)) }()
	select {
	case <-d.started:
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not start")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest("POST", "/v1/devices", strings.NewReader(`{"endpoint":"other"}`)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer lwm_test_secret")
	r.Header.Set("Idempotency-Key", "cancel-retry")
	cancelled := make(chan struct{})
	go func() { h.ServeHTTP(httptest.NewRecorder(), r); close(cancelled) }()
	select {
	case <-cancelled:
		t.Fatal("retry returned before cancellation or first response")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("cancelled retry remained blocked on first request")
	}
	live := make(chan *httptest.ResponseRecorder, 1)
	go func() { live <- request(strings.NewReader(`{"endpoint":"other"}`)) }()
	select {
	case <-live:
		t.Fatal("live retry returned before first response")
	case <-time.After(50 * time.Millisecond):
	}
	close(d.release)
	var original, replay *httptest.ResponseRecorder
	select {
	case original = <-first:
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not complete")
	}
	select {
	case replay = <-live:
	case <-time.After(2 * time.Second):
		t.Fatal("live retry did not complete")
	}
	if original.Code != 201 || replay.Code != original.Code || replay.Body.String() != original.Body.String() || replay.Header().Get("Location") != original.Header().Get("Location") {
		t.Fatalf("original: %d %s; replay: %d %s", original.Code, original.Body, replay.Code, replay.Body)
	}
}

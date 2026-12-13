package leshanapi

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

func TestConcurrentIDLessCreateDistinctInstances(t *testing.T) {
	e := newEnv(t, nil)
	e.device(testclient.Config{Endpoint: "ep"})
	reg, ok := e.srv.Store().ByEndpoint("ep")
	if !ok {
		t.Fatal("registration missing")
	}
	type result struct {
		c   *call
		err error
	}
	calls := make(chan result, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			r := httptest.NewRequest("POST", "/api/clients/ep/16", strings.NewReader(`{"kind":"instance","resources":[{"id":0,"kind":"multipleResource","type":"STRING","values":{"0":"test"}}]}`))
			r.Header.Set("Content-Type", "application/json")
			c, err := e.api.create(e.srv, reg, r, []string{"16"})
			calls <- result{c, err}
		}()
	}
	close(start)
	a, b := <-calls, <-calls
	if a.err != nil || b.err != nil {
		t.Fatalf("create: %v, %v", a.err, b.err)
	}
	var x, y responseJSON
	if err := a.c.render(&server.Response{}, &x); err != nil {
		t.Fatal(err)
	}
	if err := b.c.render(&server.Response{}, &y); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = a.c.fn(ctx)
	_, _ = b.c.fn(ctx)
	if x.Location == y.Location {
		t.Fatalf("expected distinct instance IDs, got %q and %q", x.Location, y.Location)
	}
}

func TestIDLessCreateReleasesReservationOnError(t *testing.T) {
	e := newEnv(t, nil)
	e.device(testclient.Config{Endpoint: "ep"})
	reg, _ := e.srv.Store().ByEndpoint("ep")
	makeCall := func(payload string) (*call, error) {
		r := httptest.NewRequest("POST", "/api/clients/ep/16", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		return e.api.create(e.srv, reg, r, []string{"16"})
	}
	if _, err := makeCall(`{"kind":"instance","resources":[{"kind":"singleResource","type":"STRING","value":"test"}]}`); err == nil {
		t.Fatal("expected invalid resource error")
	}
	payload := `{"kind":"instance","resources":[{"id":0,"kind":"multipleResource","type":"STRING","values":{"0":"test"}}]}`
	c, err := makeCall(payload)
	if err != nil {
		t.Fatal(err)
	}
	var first responseJSON
	_ = c.render(&server.Response{}, &first)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.fn(ctx); err == nil {
		t.Fatal("expected cancelled create to fail")
	}
	next, err := makeCall(payload)
	if err != nil {
		t.Fatal(err)
	}
	defer next.cleanup()
	var second responseJSON
	_ = next.render(&server.Response{}, &second)
	if first.Location != "/16/1" || second.Location != first.Location {
		t.Fatalf("reservation leaked: first %q, next %q", first.Location, second.Location)
	}
}

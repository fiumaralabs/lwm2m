package http

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
)

// A Send whose values cannot be stored gets 503, not 204 (#1055).
func TestSendThatIsNotStoredIsRefused(t *testing.T) {
	srv := server.New(server.Config{OnSendPersist: func(server.SendReceived) error { return errors.New("store down") }})
	defer srv.Close()
	e := &env{srv: srv, http: httptest.NewServer(New(srv, Config{}))}
	defer e.http.Close()
	e.register(t, "", "</3/0>")
	if res := e.do(t, "POST", "/dp", "application/senml+json", `[{"n":"/3/0/9","v":80}]`); res.StatusCode != 503 {
		t.Errorf("Send = %d, want 503", res.StatusCode)
	}
}

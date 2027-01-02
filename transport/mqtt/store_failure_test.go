package mqtt

import (
	"errors"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
)

// A Send whose values cannot be stored gets 503, not 204 (#1055).
func TestSendThatIsNotStoredIsRefused(t *testing.T) {
	srv := server.New(server.Config{OnSendPersist: func(server.SendReceived) error { return errors.New("store down") }})
	defer srv.Close()
	addr := startBroker(t, nil)
	b, err := New(srv, Config{Broker: "mqtt://" + addr})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	c := newClient(t, addr, "lwm2m/rd/"+ep)
	c.register(t)
	if r := c.call(&Message{Operation: u64(OpSend), CT: u64(110), Payload: []byte(`[{"n":"/3/0/9","v":80}]`)}); *r.Result != 503 {
		t.Errorf("Send = %d, want 503", *r.Result)
	}
}

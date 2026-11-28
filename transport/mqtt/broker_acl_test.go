package mqtt

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
)

func TestBrokerACLRequiresOptInForCredentials(t *testing.T) {
	for _, trust := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "trusted"}[trust], func(t *testing.T) {
			e := newEnv(t, "tenant", func(c *Config) { c.TrustBrokerACL = trust })
			if err := e.srv.Security().Put(server.SecurityInfo{Endpoint: "device01", PSKIdentity: "p", PSKKey: []byte("0123456789abcdef")}); err != nil {
				t.Fatal(err)
			}
			c := newClient(t, e.addr, e.b.Topic("device01"))
			r := c.call(&Message{Operation: u64(OpRegister), Lifetime: u64(3600), Version: str("1.2"), B: str("M"), Payload: []byte("</3/0>")})
			want := uint64(400)
			if trust {
				want = 201
			}
			if *r.Result != want {
				t.Fatalf("result %d, want %d", *r.Result, want)
			}
		})
	}
}

func TestTrustedBrokerRejectsNestedTopic(t *testing.T) {
	e := newEnv(t, "tenant", func(c *Config) { c.TrustBrokerACL = true })
	c := newClient(t, e.addr, e.b.Topic("device01/nested"))
	c.publish(&Message{Operation: u64(OpRegister), Token: 42, Lifetime: u64(3600), Version: str("1.2"), B: str("M")})
	select {
	case r := <-c.results:
		t.Fatalf("unexpected response: %+v", r)
	case <-time.After(250 * time.Millisecond):
	}
	if _, ok := e.srv.Store().ByEndpoint("device01/nested"); ok {
		t.Fatal("nested endpoint registered")
	}
}

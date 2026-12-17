package leshanapi

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestRegistrationObjectLinksEchoUpdate(t *testing.T) {
	e := newEnv(t, nil)
	c := testclient.New(testclient.Config{Endpoint: "links"})
	if err := c.Dial(e.udp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	payload := `</>;rt="oma.lwm2m";ct=110,</1/0>,</3>;ver=1.1,</5/0>;foo=bar`
	r, err := c.RegisterRaw(e.ctx, []string{"ep=links", "lt=600", "lwm2m=1.1"}, []byte(payload), true)
	if err != nil || r.Code != codes.Created {
		t.Fatalf("register: %v %v", r, err)
	}
	reg := must(t)(e.l.get("/clients/links")).(map[string]any)
	golden(t, "registration links", reg["objectLinks"], `[{"url":"/","attributes":{"rt":"\"oma.lwm2m\"","ct":"110"}},{"url":"/1/0","attributes":{}},{"url":"/3","attributes":{"ver":"1.1"}},{"url":"/5/0","attributes":{"foo":"bar"}}]`)
	golden(t, "available instances", reg["availableInstances"], `{"1":[0],"5":[0]}`)
	r, err = c.Update(e.ctx, nil, []byte(`</3/0>;foo=changed,</1/0>`))
	if err != nil || r.Code != codes.Changed {
		t.Fatalf("update: %v %v", r, err)
	}
	reg = must(t)(e.l.get("/clients/links")).(map[string]any)
	golden(t, "updated links", reg["objectLinks"], `[{"url":"/3/0","attributes":{"foo":"changed"}},{"url":"/1/0","attributes":{}}]`)
}

func TestRegistrationObjectLinksFallback(t *testing.T) {
	for _, raw := range []string{"", "</3/0>,broken"} {
		t.Run(raw, func(t *testing.T) {
			reg := &server.Registration{RawLinks: raw, Objects: []link.Object{{ID: 3, Version: "1.1", Instances: []uint16{2, 0}}}}
			j := newRegistrationJSON(reg, nil)
			golden(t, "fallback links", j.ObjectLinks, `[{"url":"/3/0","attributes":{"ver":"1.1"}},{"url":"/3/2","attributes":{}}]`)
			golden(t, "available instances", j.AvailableInstances, `{"3":[0,2]}`)
		})
	}
}

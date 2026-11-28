package apiv1

import (
	"encoding/json"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
)

func TestBrokerRegistrationIdentity(t *testing.T) {
	o, r := registrationFixture(t)
	r.Identity = server.Identity{Mode: server.ModeBroker, BrokerPrincipal: "pump"}
	h := New(o)
	for _, path := range []string{"/v1/devices/pump/registration", "/v1/devices/pump"} {
		w := deviceRequest(h, "GET", path, "")
		var body map[string]json.RawMessage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		if path == "/v1/devices/pump" {
			if err := json.Unmarshal(body["registration"], &body); err != nil {
				t.Fatal(err)
			}
		}
		var id map[string]any
		if err := json.Unmarshal(body["identity"], &id); err != nil || id["mode"] != "broker" {
			t.Fatal(w.Body.String())
		}
	}
}

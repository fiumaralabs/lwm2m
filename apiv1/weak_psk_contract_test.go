package apiv1

import (
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
)

func TestWeakPSKProvisioning(t *testing.T) {
	s := server.New(server.Config{})
	defer s.Close()
	keys := deviceKeys()
	c := keys.entries["test"]
	c.scopes += "credentials:write,bootstrap:write,"
	keys.entries["test"] = c
	h := New(Options{Keys: keys, Server: s})
	if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"psktest"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, endpoint := range []string{"credentials", "bootstrap"} {
		t.Run(endpoint, func(t *testing.T) {
			body := func(key string) string {
				if endpoint == "credentials" {
					return `{"psk":{"identity":"id","key":"hex:` + key + `"}}`
				}
				return `{"servers":[{"shortServerId":1,"security":{"psk":{"identity":"id","key":"hex:` + key + `"}}}]}`
			}
			path := "/v1/devices/psktest/" + endpoint
			w := deviceRequest(h, "PUT", path, body("000102030405060708090a0b0c0d0e0f"))
			if w.Code != 400 || !strings.Contains(w.Body.String(), "BS-10") {
				t.Errorf("weak: %d %s", w.Code, w.Body.String())
			}
			w = deviceRequest(h, "PUT", path, body("a5e112b03c7789d42e50c981a693ff"))
			if w.Code != 400 || !strings.Contains(w.Body.String(), "BS-10") {
				t.Errorf("short: %d %s", w.Code, w.Body.String())
			}
			w = deviceRequest(h, "PUT", path, body("a5e112b03c7789d42e50c981a693ff06"))
			if w.Code != 200 && w.Code != 201 && w.Code != 204 {
				t.Errorf("strong: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

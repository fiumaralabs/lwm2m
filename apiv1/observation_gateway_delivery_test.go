package apiv1

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestGatewayObservationDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, version, prefix, paths, attrs, status string
		writes                                      int
	}{
		{"attributes10_rejected", "1.0", "d01", `["/3/0/0"]`, `,"attributes":{"pmin":60}`, "failed", 0},
		{"attributes11", "1.1", "d01", `["/3/0/0"]`, `,"attributes":{"pmin":60}`, "active", 1},
		{"composite", "1.1", "d01", `["/3/0/0","/3/0/1"]`, ``, "active", 0},
		{"composite_attributes", "1.2", "d01", `["/3/0/0","/3/0/1"]`, `,"attributes":{"pmin":60}`, "active", 2},
		{"unknown_attributes", "1.1", "unknown", `["/3/0/0"]`, `,"attributes":{"pmin":60}`, "failed", 0},
		{"unknown_attributes12", "1.2", "unknown", `["/3/0/0"]`, `,"attributes":{"pmin":60}`, "failed", 0},
		{"unknown_composite", "1.1", "unknown", `["/3/0/0","/3/0/1"]`, ``, "failed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d *ObservationDelivery
			srv := server.New(server.Config{OnEvent: func(e server.Event) { d.HandleEvent(e) }})
			defer srv.Close()
			state := &memory.State{}
			d = NewObservationDelivery(srv, &memory.Observations{}, state, &memory.Events{}, "default")
			keys := deviceKeys()
			k := keys.entries["test"]
			k.scopes += "operations:write,"
			keys.entries["test"] = k
			h := New(Options{Keys: keys, Observations: d, State: state})
			deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"gw"}`)
			b := coap.New(srv)
			defer b.Close()
			addr, err := b.ListenUDP("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			c := testclient.New(testclient.Config{Endpoint: "gw", Version: tc.version})
			defer c.Close()
			c.Set(lwm2m.MustParsePath("/25/0/0"), lwm2m.String("device"))
			c.Set(lwm2m.MustParsePath("/25/0/1"), lwm2m.String("d01"))
			c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
				if r.Path == "/25" {
					return 0, nil, nil, false
				}
				if r.Code == codes.PUT {
					return codes.Changed, nil, nil, true
				}
				return codes.Content, nil, nil, true
			})
			if err = c.Dial(addr.String()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err = c.Register(ctx); err != nil {
				t.Fatal(err)
			}
			body := `{"paths":` + tc.paths + `,"prefix":"` + tc.prefix + `","format":"senml-json"` + tc.attrs + `}`
			w := deviceRequest(h, "POST", "/v1/devices/gw/observations", body)
			var v store.Observation
			if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
				t.Fatalf("create: %d %s", w.Code, w.Body.String())
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				v, err = d.Get("default", v.ID)
				if err != nil {
					t.Fatal(err)
				}
				if v.Status == tc.status {
					break
				}
				if v.Status == "failed" || time.Now().After(deadline) {
					t.Fatalf("want %s: status=%s error=%s", tc.status, v.Status, v.Error)
				}
				time.Sleep(time.Millisecond)
			}
			if tc.status == "failed" {
				want := "unknown"
				if tc.version == "1.0" {
					want = "1.1 or later"
				}
				if !strings.Contains(string(v.Error), want) {
					t.Fatalf("unexpected error: %s", v.Error)
				}
			}
			writes, observes, registryReads := 0, 0, 0
			for _, r := range c.Requests() {
				if r.Path == "/25" {
					registryReads++
					continue
				}
				if tc.prefix == "unknown" {
					t.Fatalf("request to unknown device: %+v", r)
				}
				if r.Code == codes.PUT {
					writes++
					if !strings.HasPrefix(r.Path, "/d01/3/0/") || len(r.Queries) != 1 || r.Queries[0] != "pmin=60" {
						t.Fatalf("write: %+v", r)
					}
					continue
				}
				observes++
				if r.Observe == nil || *r.Observe != 0 {
					t.Fatalf("observe: %+v", r)
				}
				if strings.Contains(tc.paths, `,`) {
					if r.Code != codes.Code(5) || r.Path != "/" || !strings.Contains(string(r.Body), "/d01/3/0/0") || !strings.Contains(string(r.Body), "/d01/3/0/1") {
						t.Fatalf("composite: %+v body=%s", r, r.Body)
					}
				} else if r.Path != "/d01/3/0/0" {
					t.Fatalf("observe: %+v", r)
				}
			}
			if tc.prefix == "unknown" && registryReads == 0 {
				t.Fatal("unknown prefix was not checked against /25")
			}
			if writes != tc.writes || (tc.status == "active" && observes != 1) {
				t.Fatalf("writes=%d observes=%d", writes, observes)
			}
		})
	}
}

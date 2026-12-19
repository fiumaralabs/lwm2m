package server_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// The client simulates errors; this does not exercise a physical device.
func TestETSFirmwareErrorResults(t *testing.T) {
	cases := []struct {
		id         string
		result     int64
		finalState int64
		pull       string
	}{
		{"773", 2, 0, ""},
		{"774", 3, 0, ""}, // Object 5 assigns 3 to out of RAM; ETS prints 2.
		{"775", 4, 0, "disconnect"},
		{"776", 5, 0, ""},
		{"777", 6, 1, ""}, // ETS specifies a final Downloading state here.
		{"778", 7, 0, "invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			h := newHarness(t)
			endpoint := "ets-" + tc.id
			c := h.device(testclient.Config{Endpoint: endpoint, Version: "1.1"})
			f := testclient.NewFirmware(c, testclient.FirmwareConfig{
				Version: "1.1", Delivery: 2, Protocols: []int64{2},
				Verify: func([]byte) int64 { return tc.result },
			})
			t.Cleanup(f.Close)
			r, err := f.Register(h.ctx)
			mustCode(t, r, err, "2.01")
			format := lwm2m.FormatTLV
			ob, initial, err := h.srv.Observe(h.ctx, endpoint, p("/5/0"), server.ObserveOptions{Accept: &format})
			mustResp(t, initial, err, "2.05")
			if ob == nil {
				t.Fatal("missing observation")
			}
			observeReq, ok := c.LastRequest()
			if !ok || observeReq.Observe == nil || *observeReq.Observe != 0 {
				t.Fatal("missing observe request")
			}
			etsFirmwareHas(t, initial, "/5/0/3", lwm2m.Integer(0))
			etsFirmwareHas(t, initial, "/5/0/5", lwm2m.Integer(0))
			initialRead := etsFirmwareRead(t, h, endpoint)
			etsFirmwareHas(t, initialRead, "/5/0/3", lwm2m.Integer(0))
			etsFirmwareHas(t, initialRead, "/5/0/5", lwm2m.Integer(0))
			// Hold the worker after its first notification so the intermediate
			// Downloading state cannot race with the simulated failure.
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			c.SetNotifyHook(func(testclient.Notification) { once.Do(func() { close(entered); <-release }) })
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			var interrupted chan error
			if tc.pull == "" {
				etsFirmwarePush(t, h, c, endpoint, []byte("test firmware"))
			} else {
				uri := "://invalid"
				if tc.pull == "disconnect" {
					interrupted = make(chan error, 1)
					pkg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Length", "64")
						if n, err := w.Write([]byte("partial firmware")); err != nil || n != len("partial firmware") {
							interrupted <- fmt.Errorf("write partial firmware: n=%d err=%v", n, err)
							return
						}
						w.(http.Flusher).Flush()
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							interrupted <- err
							return
						}
						interrupted <- conn.Close()
					}))
					t.Cleanup(pkg.Close)
					uri = pkg.URL + "/firmware"
				}
				path := p("/5/0/1")
				resp, e := h.srv.Write(h.ctx, endpoint, path, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.String(uri))}, server.WriteOptions{})
				mustResp(t, resp, e, "2.04")
			}
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("missing downloading notification")
			}
			n, ok := waitNotification(h, ob, 5*time.Second)
			if !ok || n.Response.Code != codes.Content {
				t.Fatalf("downloading notification: %+v", n)
			}
			etsFirmwareHas(t, n.Response, "/5/0/3", lwm2m.Integer(1))
			etsFirmwareHas(t, n.Response, "/5/0/5", lwm2m.Integer(0))
			state := etsFirmwareRead(t, h, endpoint)
			etsFirmwareHas(t, state, "/5/0/3", lwm2m.Integer(1))
			etsFirmwareHas(t, state, "/5/0/5", lwm2m.Integer(0))
			if tc.id == "777" {
				// The shared firmware emulator normally returns to Idle on all
				// verification failures. Script the ETS-specific final state.
				c.SetNotifyHook(nil)
				c.Set(p("/5/0/5"), lwm2m.Integer(tc.result))
			} else {
				unblock()
			}
			if interrupted != nil {
				select {
				case err := <-interrupted:
					if err != nil {
						t.Fatalf("interrupt firmware download: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("firmware response was not interrupted")
				}
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				n, ok = waitNotification(h, ob, time.Until(deadline))
				if !ok {
					t.Fatalf("missing result %d notification", tc.result)
				}
				if n.Response.Code != codes.Content {
					t.Fatalf("failure notification: %+v", n)
				}
				found := false
				for _, node := range n.Response.Nodes {
					if node.Path == p("/5/0/5") && node.Value.Equal(lwm2m.Integer(tc.result)) {
						found = true
					}
				}
				if !found {
					continue
				}
				etsFirmwareHas(t, n.Response, "/5/0/3", lwm2m.Integer(tc.finalState))
				etsFirmwareHas(t, n.Response, "/5/0/5", lwm2m.Integer(tc.result))
				state = etsFirmwareRead(t, h, endpoint)
				etsFirmwareHas(t, state, "/5/0/3", lwm2m.Integer(tc.finalState))
				etsFirmwareHas(t, state, "/5/0/5", lwm2m.Integer(tc.result))
				return
			}
		})
	}
}

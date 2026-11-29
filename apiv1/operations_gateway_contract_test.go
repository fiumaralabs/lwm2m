package apiv1

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/codec/senml"
	"github.com/fiumaralabs/lwm2m/codec/tlv"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestOperationGatewayPrefixContract(t *testing.T) {
	keys := deviceKeys()
	entry := keys.entries["test"]
	entry.scopes += "operations:write,"
	keys.entries["test"] = entry
	st := memory.NewOperations()
	var executor *operations.Executor
	srv := server.New(server.Config{OnEvent: func(ev server.Event) { executor.HandleEvent(ev) }})
	defer srv.Close()
	executor = operations.NewExecutor(srv, st, operations.ExecutorOptions{})
	defer executor.Close()
	b := coap.New(srv)
	defer b.Close()
	addr, err := b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{Keys: keys, Server: srv, Operations: st, Executor: executor})
	deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"pump"}`)
	c := testclient.New(testclient.Config{Endpoint: "pump"})
	defer c.Close()
	c.Set(lwm2m.MustParsePath("/25/0/0"), lwm2m.String("device"))
	c.Set(lwm2m.MustParsePath("/25/0/1"), lwm2m.String("d01"))
	var endDeviceValue atomic.Int64
	c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Path == "/" && (r.Code == 5 || r.Code == 7) {
			records, err := senml.CBOR.DecodeRecords(r.Body)
			if err != nil || len(records) == 0 {
				return codes.BadRequest, nil, nil, true
			}
			base := ""
			for _, record := range records {
				if record.BaseName != "" {
					base = record.BaseName
				}
				if !strings.HasPrefix(base+record.Name, "/d01/") {
					return codes.NotFound, nil, nil, true
				}
			}
			if r.Code == 5 {
				f := lwm2m.FormatSenMLCBOR
				body, err := senml.CBOR.Encode(lwm2m.Root, []lwm2m.Node{{Prefix: "d01", Path: lwm2m.MustParsePath("/1/0/1"), Value: lwm2m.Integer(endDeviceValue.Load())}})
				if err != nil {
					panic(err)
				}
				return codes.Content, &f, body, true
			}
			nodes, err := senml.CBOR.Decode(lwm2m.Root, r.Body, nil)
			if err != nil || len(nodes) != 1 || nodes[0].Prefix != "d01" || nodes[0].Path != lwm2m.MustParsePath("/1/0/1") {
				return codes.BadRequest, nil, nil, true
			}
			endDeviceValue.Store(nodes[0].Value.Int)
			return codes.Changed, nil, nil, true
		}
		if r.Path == "/d01/1" {
			f := lwm2m.FormatTLV
			b, err := (tlv.Codec{}).Encode(lwm2m.NewPath(1), []lwm2m.Node{lwm2m.ValueNode(lwm2m.NewPath(1, 3, 0), lwm2m.Integer(1))})
			if err != nil {
				panic(err)
			}
			return codes.Content, &f, b, true
		}
		if strings.HasPrefix(r.Path, "/d01/") {
			return codes.Changed, nil, nil, true
		}
		return 0, nil, nil, false
	})
	if err := c.Dial(addr.String()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Register(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body, path string }{
		{"set-lifetime", `{"type":"set-lifetime","prefix":"d01","lifetimeSeconds":300}`, "/d01/1/3/1"},
		{"set-binding", `{"type":"set-binding","prefix":"d01","binding":"UQ"}`, "/d01/1/3/7"},
		{"set-preferred-transport", `{"type":"set-preferred-transport","prefix":"d01","binding":"U"}`, "/d01/1/3/22"},
		{"set-profile-hash-algorithm", `{"type":"set-profile-hash-algorithm","prefix":"d01","suite":6}`, "/d01/1/3/27"},
		{"sync-clock", `{"type":"sync-clock","prefix":"d01"}`, "/d01/3/0/13"},
		{"write-attributes", `{"type":"write-attributes","prefix":"d01","path":"/3/0/9","attributes":{"pmin":10}}`, "/d01/3/0/9"},
		{"discover", `{"type":"discover","prefix":"d01","path":"/3/0"}`, "/d01/3/0"},
		{"write", `{"type":"write","prefix":"d01","path":"/3/0/9","values":[{"path":"/3/0/9","type":"integer","value":5}]}`, "/d01/3/0/9"},
		{"execute", `{"type":"execute","prefix":"d01","path":"/3/0/4"}`, "/d01/3/0/4"},
		{"delete", `{"type":"delete","prefix":"d01","path":"/3303/0"}`, "/d01/3303/0"},
		{"create-explicit", `{"type":"create","prefix":"d01","path":"/3303","values":[{"path":"/3303/0/5700","type":"float","value":1}]}`, "/d01/3303"},
		{"create-auto", `{"type":"create","prefix":"d01","path":"/3303","values":[{"path":"/3303/5700","type":"float","value":1}]}`, "/d01/3303"},
		{"write-composite", `{"type":"write","prefix":"d01","values":[{"path":"/1/0/1","type":"integer","value":42}]}`, "/"},
		{"read-composite", `{"type":"read","prefix":"d01","paths":["/3/0/0","/1/0/1"]}`, "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := deviceRequest(h, "POST", "/v1/devices/pump/operations", tc.body)
			if w.Code != 202 {
				t.Fatalf("POST: %d %s", w.Code, w.Body.String())
			}
			w = deviceRequest(h, "GET", w.Header().Get("Location")+"?wait=2", "")
			if w.Code != 200 || !containsStatus(w.Body.Bytes(), operations.Succeeded) {
				t.Fatalf("result: %d %s", w.Code, w.Body.String())
			}
			req, _ := c.LastRequest()
			if req.Path != tc.path {
				t.Fatalf("path = %q, want %q", req.Path, tc.path)
			}
			if tc.name == "write-attributes" && (req.Code != codes.PUT || strings.Join(req.Queries, "&") != "pmin=10" || req.Format != nil || len(req.Body) != 0) {
				t.Fatalf("write-attributes request: %+v", req)
			}
			if strings.HasSuffix(tc.name, "composite") {
				records, err := senml.CBOR.DecodeRecords(req.Body)
				if err != nil || len(records) == 0 {
					t.Fatalf("composite payload: %v %v", records, err)
				}
				base := ""
				for _, record := range records {
					if record.BaseName != "" {
						base = record.BaseName
					}
					if !strings.HasPrefix(base+record.Name, "/d01/") {
						t.Fatalf("not routed to end device: %+v", record)
					}
				}
				if tc.name == "read-composite" && !strings.Contains(w.Body.String(), `"value":42`) {
					t.Fatalf("read result: %d %s", w.Code, w.Body.String())
				}
			}
			w = deviceRequest(h, "POST", "/v1/devices/pump/operations", strings.Replace(tc.body, `"d01"`, `"unknown"`, 1))
			if w.Code != 202 {
				t.Fatalf("unknown POST: %d %s", w.Code, w.Body.String())
			}
			w = deviceRequest(h, "GET", w.Header().Get("Location")+"?wait=2", "")
			if w.Code != 200 || !containsStatus(w.Body.Bytes(), operations.Failed) {
				t.Fatalf("unknown result: %d %s", w.Code, w.Body.String())
			}
			if tc.name == "read-composite" && !strings.Contains(w.Body.String(), `"code":"transport"`) || tc.name == "write-composite" && !strings.Contains(w.Body.String(), `"code":"encode"`) {
				t.Fatalf("unknown prefix error: %s", w.Body.String())
			}
			if req, _ := c.LastRequest(); req.Path != "/25" {
				t.Fatalf("unknown prefix sent to %q", req.Path)
			}
		})
	}
	for _, body := range []string{
		`{"type":"sync-clock","prefix":"42"}`,
		`{"type":"write","prefix":"42","path":"/3/0/13","values":[{"path":"/3/0/13","type":"time","value":"2025-01-02T03:04:05Z"}]}`,
	} {
		w := deviceRequest(h, "POST", "/v1/devices/pump/operations", body)
		if w.Code != 202 {
			t.Fatalf("invalid prefix POST: %d %s", w.Code, w.Body.String())
		}
		w = deviceRequest(h, "GET", w.Header().Get("Location")+"?wait=2", "")
		if w.Code != 200 || !containsStatus(w.Body.Bytes(), operations.Failed) {
			t.Fatalf("invalid prefix result: %d %s", w.Code, w.Body.String())
		}
		if req, _ := c.LastRequest(); strings.HasPrefix(req.Path, "/42/") {
			t.Fatalf("invalid prefix sent to %q", req.Path)
		}
	}
}

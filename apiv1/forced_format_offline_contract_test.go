package apiv1

import (
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestForcedFormatOfflineVersionTransition(t *testing.T) {
	keys := deviceKeys()
	entry := keys.entries["test"]
	entry.scopes += "operations:write,"
	keys.entries["test"] = entry
	st := memory.NewOperations()
	srv := server.New(server.Config{})
	defer srv.Close()
	executor := operations.NewExecutor(srv, st, operations.ExecutorOptions{})
	defer executor.Close()
	h := New(Options{Keys: keys, Server: srv, Operations: st, Executor: executor})
	deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"pump"}`)
	peer := &autoCreatePeer{}
	resp, after := srv.HandleUplink(peer, &server.Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=pump", "lwm2m=1.1", "lt=300"}, Payload: []byte("</3303/0>")})
	after()
	if resp.Code != codes.Created {
		t.Fatalf("register: %+v", resp)
	}
	body := `{"type":"write","path":"/3303/0","format":"lwm2m-cbor","values":[{"path":"/3303/0/5700","type":"float","value":23}]}`
	w := deviceRequest(h, "POST", "/v1/devices/pump/operations", body)
	if w.Code != 400 {
		t.Fatalf("1.1 POST: %d %s", w.Code, w.Body.String())
	}
	resp, after = srv.HandleUplink(peer, &server.Message{Code: codes.DELETE, Path: "/" + strings.Join(resp.Location, "/")})
	after()
	if resp.Code != codes.Deleted {
		t.Fatalf("deregister: %+v", resp)
	}
	for _, offlineBody := range []string{
		body,
		`{"type":"create","path":"/3303","format":"lwm2m-cbor","values":[{"path":"/3303/1/5700","type":"float","value":23}]}`,
		`{"type":"write","format":"senml-etch-json","values":[{"path":"/3303/0/5700","type":"float","value":23}]}`,
		`{"type":"write","format":"senml-json","values":[{"path":"/3303/0/5700","type":"float","value":23}]}`,
	} {
		w = deviceRequest(h, "POST", "/v1/devices/pump/operations", offlineBody)
		if w.Code != 400 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/problem+json") {
			t.Fatalf("offline POST: %d %s", w.Code, w.Body.String())
		}
	}
	resp, after = srv.HandleUplink(peer, &server.Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=pump", "lwm2m=1.2", "lt=300"}, Payload: []byte("</3303/0>")})
	after()
	if resp.Code != codes.Created {
		t.Fatalf("re-register: %+v", resp)
	}
	w = deviceRequest(h, "POST", "/v1/devices/pump/operations", body)
	if w.Code != 202 {
		t.Fatalf("1.2 POST: %d %s", w.Code, w.Body.String())
	}
}

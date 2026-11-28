package storetest

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/store"
)

// State checks the shared last-known resource snapshot contract.
func State(t *testing.T, s store.State) {
	t.Helper()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	record := func(tenant, device, prefix, kind, status, result string) {
		t.Helper()
		err := s.Record(operations.Operation{Tenant: tenant, Device: device, Prefix: prefix, Type: kind, Status: operations.Status(status), CompletedAt: &now, Result: json.RawMessage(result)})
		if err != nil {
			t.Fatal(err)
		}
	}
	list := func(tenant, device, prefix string, paths ...string) []store.StateValue {
		t.Helper()
		values, err := s.List(tenant, device, prefix, paths)
		if err != nil {
			t.Fatal(err)
		}
		return values
	}
	payload := `{"values":[{"path":"/3/0/1","type":"integer","value":1},{"path":"/30/0/1","type":"integer","value":2}]}`
	record("a", "device", "", "read", "succeeded", payload)
	record("a", "device", "", "read", "failed", `{"values":[{"path":"/3/0/1","type":"integer","value":99}]}`)
	record("b", "device", "", "read", "succeeded", `{"values":[{"path":"/3/0/1","type":"integer","value":8}]}`)
	record("a", "device", "/gateway", "read", "succeeded", `{"values":[{"path":"/3/0/1","type":"integer","value":7}]}`)
	now = now.Add(time.Second)
	record("a", "device", "", "write", "succeeded", `{"values":[{"path":"/3/0/1","type":"integer","value":3}]}`)
	for _, tc := range []struct{ tenant, device, prefix, path, want string }{
		{"a", "device", "", "/3", "3"},
		{"a", "device", "/gateway", "/3", "7"},
		{"b", "device", "", "/3", "8"},
		{"a", "device", "", "/30", "2"},
	} {
		got := list(tc.tenant, tc.device, tc.prefix, tc.path)
		if len(got) != 1 || string(got[0].Value) != tc.want {
			t.Fatalf("list %+v: %+v", tc, got)
		}
	}
	if got := list("a", "other", ""); len(got) != 0 {
		t.Fatalf("other device: %+v", got)
	}
	if got := list("a", "device", "", "/3", "/30"); len(got) != 2 {
		t.Fatalf("multiple paths: %+v", got)
	}
	got := list("a", "device", "", "/3")
	if got[0].Source != "write" || !got[0].ReceivedAt.Equal(now) {
		t.Fatalf("incorrect metadata: %+v", got[0])
	}
	if err := s.Record(operations.Operation{Tenant: "a", Device: "device", Type: "delete", Status: operations.Succeeded, CompletedAt: &now, Request: json.RawMessage(`{"path":"/3"}`)}); err != nil {
		t.Fatal(err)
	}
	if got := list("a", "device", ""); len(got) != 1 || got[0].Path != "/30/0/1" {
		t.Fatalf("subtree deletion: %+v", got)
	}
	if got := list("b", "device", ""); len(got) != 1 {
		t.Fatalf("delete crossed tenant: %+v", got)
	}
	if got := list("a", "device", "/gateway"); len(got) != 1 {
		t.Fatalf("delete crossed prefix: %+v", got)
	}
}

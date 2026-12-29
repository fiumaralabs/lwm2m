package storetest

import (
	"errors"
	"reflect"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store"
)

// TrustAnchors checks persistence, isolation and mutation semantics. reopen closes
// the existing store and returns a store on the same database.
func TrustAnchors(t *testing.T, s apiv1.TrustAnchorStore, reopen func() apiv1.TrustAnchorStore) {
	t.Helper()
	a := apiv1.TrustAnchor{ID: "b", Name: "first", PEM: "pem", Certificates: []apiv1.TrustAnchorCertificate{{Fingerprint: "one"}}}
	b := apiv1.TrustAnchor{ID: "a", Certificates: []apiv1.TrustAnchorCertificate{{Fingerprint: "two"}}}
	if err := s.Create("one", a); err != nil {
		t.Fatal(err)
	}
	if err := s.Create("one", a); !errors.Is(err, apiv1.ErrTrustAnchorDuplicate) {
		t.Fatalf("duplicate id: %v", err)
	}
	if err := s.Create("one", apiv1.TrustAnchor{ID: "c", Certificates: a.Certificates}); !errors.Is(err, apiv1.ErrTrustAnchorDuplicate) {
		t.Fatalf("duplicate fingerprint: %v", err)
	}
	if err := s.Create("one", b); err != nil {
		t.Fatal(err)
	}
	if got := s.List("one"); len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("order: %+v", got)
	}
	if err := s.Create("two", a); err != nil {
		t.Fatal(err)
	}
	if err := s.Create("two", b); !errors.Is(err, apiv1.ErrTrustAnchorLimit) {
		t.Fatalf("global limit: %v", err)
	}
	s = reopen()
	if got, ok := s.Get("one", "b"); !ok || !reflect.DeepEqual(got, a) {
		t.Fatalf("reopen: %+v %v", got, ok)
	}
	if got, ok := s.Get("two", "b"); !ok || !reflect.DeepEqual(got, a) {
		t.Fatalf("tenant: %+v %v", got, ok)
	}
	if found, matched := s.DeleteMatch("one", "b", store.WebhookMatch{Required: true, Tags: []string{"bad"}}); !found || matched {
		t.Fatalf("conditional delete: %v %v", found, matched)
	}
	if !s.Delete("one", "b") || s.Delete("one", "b") {
		t.Fatal("delete semantics")
	}
	if _, ok := s.Get("two", "b"); !ok {
		t.Fatal("cross-tenant delete")
	}
	result := s.CreateResult("one", "key", apiv1.TrustAnchorResult{Anchor: &a})
	if result.Problem != nil || result.Anchor == nil || !result.Anchor.Manual {
		t.Fatalf("create result: %+v", result)
	}
	s = reopen()
	replay, ok := s.Replay("one", "key")
	if !ok || replay.Anchor == nil || replay.Anchor.ID != a.ID || replay.Anchor.PEM != "" {
		t.Fatalf("durable replay: %+v %v", replay, ok)
	}
	if _, ok := s.Replay("two", "key"); ok {
		t.Fatal("cross-tenant replay")
	}
	if got := s.CreateResult("one", "key", apiv1.TrustAnchorResult{}); !reflect.DeepEqual(got, replay) {
		t.Fatalf("replayed result: %+v", got)
	}
}

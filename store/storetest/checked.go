package storetest

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store"
)

// CheckedLookups verifies that durable stores tell a failure from a missing
// record. closeDB makes every later call fail.
func CheckedLookups(t *testing.T, credentials store.OSCORECredentials, hooks store.Webhooks, anchors apiv1.TrustAnchorStore, closeDB func() error) {
	t.Helper()
	checked, ok := anchors.(apiv1.CheckedTrustAnchorStore)
	if !ok {
		t.Fatal("trust anchor store cannot report failures")
	}
	const tenant = "checked-lookups"
	calls := map[string]func() (bool, error){
		"OSCORE credential": func() (bool, error) {
			_, ok, err := store.GetOSCORECredential(credentials, tenant, "missing")
			return ok, err
		},
		"webhook replay": func() (bool, error) {
			_, ok, err := store.ReplayWebhook(hooks, tenant, "", "missing")
			return ok, err
		},
		"trust anchor": func() (bool, error) { _, ok, err := checked.GetChecked(tenant, "missing"); return ok, err },
		"trust anchor list": func() (bool, error) {
			list, err := checked.ListChecked(tenant)
			return len(list) > 0, err
		},
		"trust anchor replay": func() (bool, error) { _, ok, err := checked.ReplayChecked(tenant, "missing"); return ok, err },
		"trust anchor delete": func() (bool, error) {
			found, _, err := checked.DeleteMatchChecked(tenant, "missing", store.WebhookMatch{})
			return found, err
		},
	}
	for name, call := range calls {
		if ok, err := call(); ok || err != nil {
			t.Errorf("%s that is missing = %v, %v; want no error", name, ok, err)
		}
	}
	if err := closeDB(); err != nil {
		t.Fatal(err)
	}
	for name, call := range calls {
		if ok, err := call(); ok || err == nil {
			t.Errorf("%s from a failed store = %v, %v; want an error", name, ok, err)
		}
	}
}

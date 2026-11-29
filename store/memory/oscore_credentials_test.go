package memory_test

import (
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
)

func TestOSCORECredentials(t *testing.T) {
	storetest.OSCORECredentials(t, &memory.OSCORECredentials{})
}

func TestDeviceDeleteRemovesOSCORECredentials(t *testing.T) {
	d := &memory.Devices{}
	provider, ok := any(d).(interface {
		OSCORECredentials() store.OSCORECredentials
	})
	if !ok {
		t.Fatal("device store does not expose OSCORE credentials")
	}
	creds := provider.OSCORECredentials()
	for _, tenant := range []string{"a", "b"} {
		if _, err := d.Create(tenant, store.Device{Endpoint: "node"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := creds.Put("a", "node", oscore.Params{MasterSecret: []byte{1}, RecipientID: []byte{2}}); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.Put("b", "node", oscore.Params{MasterSecret: []byte{1}, RecipientID: []byte{3}}); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete("a", "node"); err != nil {
		t.Fatal(err)
	}
	if _, ok := creds.Get("a", "node"); ok {
		t.Fatal("deleted device retains OSCORE credentials")
	}
	if _, ok := creds.Get("b", "node"); !ok {
		t.Fatal("other tenant lost credentials")
	}
}

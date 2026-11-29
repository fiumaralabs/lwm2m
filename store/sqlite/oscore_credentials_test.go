package sqlite_test

import (
	"bytes"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func oscoreStore(t *testing.T, d *sqlite.Devices) store.OSCORECredentials {
	t.Helper()
	provider, ok := any(d).(interface {
		OSCORECredentials() store.OSCORECredentials
	})
	if !ok {
		t.Fatal("SQLite device store does not expose OSCORE credentials")
	}
	return provider.OSCORECredentials()
}

func TestOSCORECredentials(t *testing.T) {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "credentials.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	storetest.OSCORECredentials(t, oscoreStore(t, d))
}

func TestOSCORECredentialsReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.db")
	d, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p := oscore.Params{MasterSecret: []byte{1, 2}, MasterSalt: []byte{3}, SenderID: []byte{4}, RecipientID: []byte{5}, IDContext: []byte{6}}
	if _, err := oscoreStore(t, d).Put("tenant", "device", p); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	got, ok := oscoreStore(t, d).Get("tenant", "device")
	if !ok || !reflect.DeepEqual(got.Params, p) || got.UpdatedAt.IsZero() {
		t.Fatal("credential did not survive reopen")
	}
}

func TestOSCORESenderSafetyAndDeviceDelete(t *testing.T) {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := oscoreStore(t, d)
	for _, tenant := range []string{"a", "b"} {
		if _, err := d.Create(tenant, store.Device{Endpoint: "node"}); err != nil {
			t.Fatal(err)
		}
	}
	p := oscore.Params{MasterSecret: []byte{1}, MasterSalt: []byte{2}, SenderID: []byte{3}, RecipientID: []byte{4}}
	if _, err := s.Put("a", "node", p); err != nil {
		t.Fatal(err)
	}
	q := p
	q.MasterSalt = []byte{2, 0}
	q.RecipientID = []byte{5}
	if _, err := s.Put("b", "node", q); !errors.Is(err, store.ErrDuplicateOSCORESender) {
		t.Fatalf("equivalent sender salt: %v", err)
	}
	q.SenderID = []byte{6}
	if _, err := s.Put("b", "node", q); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete("a", "node"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("a", "node"); ok {
		t.Fatal("deleted credential retained")
	}
	if got, ok := s.Get("b", "node"); !ok || !bytes.Equal(got.Params.RecipientID, []byte{5}) {
		t.Fatal("other tenant lost credential")
	}
}

func TestOSCORECredentialsConcurrentConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	a, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	stores := []store.OSCORECredentials{oscoreStore(t, a), oscoreStore(t, b)}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := stores[i].Put("tenant", string(rune('a'+i)), oscore.Params{MasterSecret: []byte{1}, SenderID: []byte{2}, RecipientID: []byte{3}})
			results <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	successes, duplicates := 0, 0
	for err := range results {
		if err == nil {
			successes++
		} else if errors.Is(err, store.ErrDuplicateOSCORERecipient) {
			duplicates++
		} else {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if successes != 1 || duplicates != 1 {
		t.Fatalf("successes=%d duplicates=%d", successes, duplicates)
	}
}

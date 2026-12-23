package postgres_test

import (
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func oscoreStore(t *testing.T, db *postgres.DB) store.OSCORECredentials {
	t.Helper()
	p, ok := any(db).(interface {
		OSCORECredentials() store.OSCORECredentials
	})
	if !ok {
		t.Fatal("PostgreSQL OSCORE credential store not implemented")
	}
	return p.OSCORECredentials()
}

func TestOSCORECredentialsContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.OSCORECredentials(t, oscoreStore(t, db))
}

func TestOSCORECredentialsReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	p := oscore.Params{MasterSecret: []byte{1, 2}, MasterSalt: []byte{3}, SenderID: []byte{4}, RecipientID: []byte{5}, IDContext: []byte{6}}
	if _, err := oscoreStore(t, db).Put("tenant", "device", p); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, ok := oscoreStore(t, db).Get("tenant", "device")
	if !ok || !reflect.DeepEqual(got.Params, p) || got.UpdatedAt.IsZero() {
		t.Fatal("credential did not survive reopen")
	}
}

func TestOSCORECredentialsUniqueness(t *testing.T) {
	dsn := testDSN(t)
	a, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	s := []store.OSCORECredentials{oscoreStore(t, a), oscoreStore(t, b)}
	p := oscore.Params{MasterSecret: []byte{1}, MasterSalt: []byte{2}, SenderID: []byte{3}, RecipientID: []byte{4}}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range s {
		wg.Add(1)
		go func(i int) { defer wg.Done(); _, errs[i] = s[i].Put("tenant", string(rune('a'+i)), p) }(i)
	}
	wg.Wait()
	if !((errs[0] == nil && errors.Is(errs[1], store.ErrDuplicateOSCORERecipient)) || (errs[1] == nil && errors.Is(errs[0], store.ErrDuplicateOSCORERecipient))) {
		t.Fatalf("concurrent recipient: %v", errs)
	}
	q := p
	q.RecipientID = []byte{5}
	q.MasterSalt = []byte{2, 0}
	if _, err := s[1].Put("tenant", "c", q); !errors.Is(err, store.ErrDuplicateOSCORESender) {
		t.Fatalf("equivalent sender: %v", err)
	}
	q.SenderID = []byte{9}
	q.RecipientID = []byte{10}
	var senderErrs [2]error
	for i := range s {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			candidate := q
			candidate.RecipientID = []byte{byte(10 + i)}
			_, senderErrs[i] = s[i].Put("tenant", string(rune('d'+i)), candidate)
		}(i)
	}
	wg.Wait()
	if !((senderErrs[0] == nil && errors.Is(senderErrs[1], store.ErrDuplicateOSCORESender)) || (senderErrs[1] == nil && errors.Is(senderErrs[0], store.ErrDuplicateOSCORESender))) {
		t.Fatalf("concurrent sender: %v", senderErrs)
	}
	q.SenderID = q.RecipientID
	if _, err := s[1].Put("tenant", "c", q); !errors.Is(err, store.ErrEqualOSCOREIDs) {
		t.Fatalf("equal ids: %v", err)
	}
}

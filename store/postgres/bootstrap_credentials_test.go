package postgres_test

import (
	"bytes"
	"fmt"
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func bootstrapStore(t *testing.T, db *postgres.DB) apiv1.BootstrapCredentialStore {
	t.Helper()
	p, ok := any(db).(interface {
		BootstrapCredentials() apiv1.BootstrapCredentialStore
	})
	if !ok {
		t.Fatal("PostgreSQL bootstrap credential store not implemented")
	}
	return p.BootstrapCredentials()
}

func TestBootstrapCredentialsContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.BootstrapCredentials(t, bootstrapStore(t, db))
}

func TestBootstrapCredentialsReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	bootstrapStore(t, db).Put("tenant", "device", apiv1.BootstrapCredential{Identity: "id", Key: []byte{1, 2}})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, ok := bootstrapStore(t, db).Get("tenant", "device")
	if !ok || got.Identity != "id" || !bytes.Equal(got.Key, []byte{1, 2}) || got.UpdatedAt.IsZero() {
		t.Fatal("credential did not survive reopen")
	}
	if _, ok := bootstrapStore(t, db).Get("other", "device"); ok {
		t.Fatal("tenant leak")
	}
}

func TestBootstrapCredentialsConcurrent(t *testing.T) {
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
	stores := []apiv1.BootstrapCredentialStore{bootstrapStore(t, a), bootstrapStore(t, b)}
	for i := 0; i < 20; i++ {
		var results [2][2]bool
		var wg sync.WaitGroup
		start := make(chan struct{})
		for j := range stores {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				<-start
				e, d := stores[j].Put(fmt.Sprint(j), "device", apiv1.BootstrapCredential{Identity: fmt.Sprint(i)})
				results[j] = [2]bool{e, d}
			}(j)
		}
		close(start)
		wg.Wait()
		if !((results[0] == [2]bool{false, false} && results[1] == [2]bool{false, true}) || (results[1] == [2]bool{false, false} && results[0] == [2]bool{false, true})) {
			t.Fatalf("concurrent insert: %v", results)
		}
		stores[0].Delete("0", "device")
		stores[1].Delete("1", "device")
	}
}

package postgres_test

import (
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func tenantStore(t *testing.T, db *postgres.DB) apiv1.TenantStore {
	t.Helper()
	p, ok := any(db).(interface{ Tenants() apiv1.TenantStore })
	if !ok {
		t.Fatal("PostgreSQL tenant store not implemented")
	}
	return p.Tenants()
}

func TestTenantsContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.Tenants(t, func() apiv1.TenantStore { return tenantStore(t, db) })
}

func TestTenantsReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	want := apiv1.Tenant{ID: "persist", Name: "Persistent", Status: "active", Limits: apiv1.TenantLimits{Devices: 42}}
	if !tenantStore(t, db).Create(want) {
		t.Fatal("create")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got, ok := tenantStore(t, db).Get(want.ID); !ok || got != want {
		t.Fatalf("reopen: %#v %v", got, ok)
	}
}

func TestTenantsConcurrentUpdate(t *testing.T) {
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
	stores := []apiv1.TenantStore{tenantStore(t, a), tenantStore(t, b)}
	if !stores[0].Create(apiv1.Tenant{ID: "counter"}) {
		t.Fatal("create")
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(s apiv1.TenantStore) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_, found, valid := s.Update("counter", func(x *apiv1.Tenant) bool { x.Limits.Devices++; return true })
				if !found || !valid {
					t.Error("update")
				}
			}
		}(stores[i%len(stores)])
	}
	wg.Wait()
	if got, ok := stores[0].Get("counter"); !ok || got.Limits.Devices != 200 {
		t.Fatalf("lost update: %#v %v", got, ok)
	}
}

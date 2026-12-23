package postgres_test

import (
	"os"
	"reflect"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/model"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestModelsContract(t *testing.T) {
	if os.Getenv("LWM2M_POSTGRES_TEST_DSN") == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN is unset")
	}
	storetest.Models(t, func() apiv1.ModelStore {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db.Models()
	})
}

func TestModelsReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	want := &model.Object{ID: 6000, Name: "persisted", Version: model.Version{Major: 1, Minor: 2}, Resources: map[uint16]*model.Resource{1: {ID: 1, Name: "test", Description: "survives"}}}
	db.Models().Put("a", want)
	db.Models().Put("b", &model.Object{ID: want.ID, Version: want.Version, Name: "other"})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := db.Models().List("a"); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("reopen: %#v", got)
	}
	if !db.Models().Delete("a", want.ID, want.Version) || len(db.Models().List("b")) != 1 {
		t.Fatal("reopen tenant deletion")
	}
}

func TestModelsClosedDatabaseFailsLoudly(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	s := db.Models()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func(){
		"list":   func() { s.List("a") },
		"put":    func() { s.Put("a", &model.Object{}) },
		"delete": func() { s.Delete("a", 1, model.V1_0) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("database failure was silently accepted")
				}
			}()
			call()
		})
	}
}

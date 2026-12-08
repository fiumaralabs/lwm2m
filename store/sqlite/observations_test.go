package sqlite_test

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestObservations(t *testing.T) {
	storetest.Observations(t, func() store.Observations {
		d, err := sqlite.Open(filepath.Join(t.TempDir(), "observations.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := d.Close(); err != nil {
				t.Error(err)
			}
		})
		return d.Observations()
	})
}

func TestReceiptDeliveryReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipts.db")
	d, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Observations().Create("a", store.Observation{Tenant: "a", ID: "id", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	update := func(v *store.Observation) { v.NotificationCount++ }
	if _, duplicate, err := d.Observations().UpdateDeliveryOnce("a", "id", "r", update); err != nil || duplicate {
		t.Fatalf("first: %v %v", duplicate, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	v, duplicate, err := d.Observations().UpdateDeliveryOnce("a", "id", "r", update)
	if err != nil || !duplicate || v.NotificationCount != 1 {
		t.Fatalf("reopen: %+v %v %v", v, duplicate, err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("DELETE FROM observations WHERE tenant=? AND id=?", "a", "id"); err != nil {
		t.Fatal(err)
	}
	if err := d.Observations().Create("a", store.Observation{Tenant: "a", ID: "id", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	v, duplicate, err = d.Observations().UpdateDeliveryOnce("a", "id", "r", update)
	if err != nil || duplicate || v.NotificationCount != 1 {
		t.Fatalf("after delete: %+v %v %v", v, duplicate, err)
	}
}

func TestObservationsReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "observations.db")
	d, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2024, 2, 3, 4, 5, 6, 789, time.UTC)
	v := store.Observation{Tenant: "tenant", ID: "id", Device: "device", Paths: []string{"/3/0"}, Attributes: map[string]json.RawMessage{"pmin": json.RawMessage(`20`)}, Persistent: true, Status: "active", Source: "api", Prefix: "gw", Format: "tlv", Accept: "cbor", EstablishedAt: &at, LastNotificationAt: &at, NotificationCount: 9, Error: json.RawMessage(`{"code":"x"}`)}
	s := d.Observations()
	if err := s.Create("tenant", v); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDelivery("tenant", "id", func(v *store.Observation) { v.NotificationCount = 12 }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateAttributes("tenant", "id", map[string]json.RawMessage{"pmax": json.RawMessage(`30`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.End("tenant", "id"); err != nil {
		t.Fatal(err)
	}
	before, err := s.Get("tenant", "id")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	after, err := d.Observations().Get("tenant", "id")
	if err != nil || !reflect.DeepEqual(before, after) || after.Status != "ended" || after.NotificationCount != 12 {
		t.Fatalf("reopen: %+v %v", after, err)
	}
	list, err := d.Observations().List("tenant", "device")
	if err != nil || len(list) != 1 || !reflect.DeepEqual(after, list[0]) {
		t.Fatalf("reopened list: %+v %v", list, err)
	}
}

func TestProfileObservationEndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.db")
	d, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	v := store.Observation{Tenant: "tenant", ID: "profile-observation", Source: "profile", ProfileID: "profile", Status: "active"}
	if err := d.Observations().Create("tenant", v); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Observations().EndProfile("tenant", v.ID, "wrong"); err == nil {
		t.Fatal("wrong profile accepted after reopen")
	}
	if err := d.Observations().EndProfile("tenant", v.ID, "profile"); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	got, err := d.Observations().Get("tenant", v.ID)
	if err != nil || got.Status != "ended" || got.ProfileID != "profile" {
		t.Fatalf("reopen: %+v %v", got, err)
	}
}

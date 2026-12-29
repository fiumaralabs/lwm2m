package postgres_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

var _ store.DeviceMetadataWriter = (*postgres.Devices)(nil)
var _ store.DeviceProfileWriter = (*postgres.Devices)(nil)

func TestDevicePatchPostgres(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s := db.Devices()
	original, err := s.Create("a", store.Device{Endpoint: "one", Name: "old", Labels: map[string]string{"old": "yes"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Create("b", store.Device{Endpoint: "one", Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	name, profile, labels := "pump", "profile", map[string]string{"site": "north"}
	got, err := s.PatchDevice("a", "one", store.DevicePatch{Name: &name, Profile: &profile, Labels: &labels})
	if err != nil || got.Name != name || got.Profile != profile || !reflect.DeepEqual(got.Labels, labels) || !got.CreatedAt.Equal(original.CreatedAt) || got.UpdatedAt.Before(original.UpdatedAt) {
		t.Fatalf("patch: %+v, %v", got, err)
	}
	labels["site"] = "mutated"
	got.Labels["site"] = "changed"
	got, err = s.Get("a", "one")
	if err != nil || got.Labels["site"] != "north" {
		t.Fatalf("owned labels: %+v %v", got, err)
	}
	if _, err = s.SetProfile("a", "one", "next"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ tenant, endpoint string }{{"a", "missing"}, {"c", "one"}} {
		if _, err = s.PatchDevice(tc.tenant, tc.endpoint, store.DevicePatch{Name: &name}); !errors.Is(err, store.ErrDeviceNotFound) {
			t.Fatalf("patch missing: %v", err)
		}
		if _, err = s.SetProfile(tc.tenant, tc.endpoint, "x"); !errors.Is(err, store.ErrDeviceNotFound) {
			t.Fatalf("profile missing: %v", err)
		}
	}
	other, err := s.Get("b", "one")
	if err != nil || other.Name != "other" || other.Profile != "" {
		t.Fatalf("tenant: %+v %v", other, err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	got, err = db.Devices().Get("a", "one")
	if err != nil || got.Name != "pump" || got.Profile != "next" || got.Labels["site"] != "north" {
		t.Fatalf("reopen: %+v %v", got, err)
	}
}

func TestDevicePatchConcurrentPostgres(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := db.Devices()
	if _, err := s.Create("a", store.Device{Endpoint: "one"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			n := fmt.Sprint(i)
			if _, e := s.PatchDevice("a", "one", store.DevicePatch{Name: &n}); e != nil {
				t.Error(e)
			}
		}(i)
		go func(i int) { defer wg.Done(); s.Seen("a", "one", time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC)) }(i)
	}
	wg.Wait()
	got, err := s.Get("a", "one")
	if err != nil || got.Name == "" || got.LastSeenAt == nil || got.LastSeenAt.Second() != 19 {
		t.Fatalf("concurrent: %+v %v", got, err)
	}
}

func TestDevicePatchHTTPPostgres(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Devices().Create("default", store.Device{Endpoint: "one"}); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte("lwm_test_secret"))
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read,devices:write\n", hash)))
	if err != nil {
		t.Fatal(err)
	}
	h := apiv1.New(apiv1.Options{Keys: keys, Devices: db.Devices()})
	r := httptest.NewRequest("PATCH", "/v1/devices/one", strings.NewReader(`{"name":"pump","labels":{"site":"north"}}`))
	r.Header.Set("Authorization", "Bearer lwm_test_secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"pump"`) || !strings.Contains(w.Body.String(), `"site":"north"`) {
		t.Fatalf("PATCH: %d %s", w.Code, w.Body.String())
	}
}

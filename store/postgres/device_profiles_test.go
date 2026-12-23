package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"github.com/jackc/pgx/v5"
)

func profiles(t *testing.T, db *postgres.DB) apiv1.DeviceProfileStore {
	t.Helper()
	p, ok := any(db).(interface {
		DeviceProfiles() apiv1.DeviceProfileStore
	})
	if !ok {
		t.Fatal("PostgreSQL device profile store not implemented")
	}
	return p.DeviceProfiles()
}

func TestDeviceProfilesContract(t *testing.T) {
	testDSN(t)
	storetest.DeviceProfiles(t, func() apiv1.DeviceProfileStore {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return profiles(t, db)
	})
}

func TestDeviceProfilesReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	s := profiles(t, db)
	want := apiv1.DeviceProfile{ID: "persist", Name: "name", Observations: json.RawMessage(`[{"path":"/3/0"}]`)}
	if _, err := s.CreateResult("tenant", "key", apiv1.ProfileCreateResult{Profile: &want}); err != nil {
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
	s = profiles(t, db)
	if got, ok := s.Get("tenant", want.ID); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("reopen profile: %#v %v", got, ok)
	}
	if got, ok := s.ReplayResult("tenant", "key"); !ok || got.Profile == nil || !reflect.DeepEqual(*got.Profile, want) {
		t.Fatalf("reopen replay: %#v %v", got, ok)
	}
	if _, ok := s.ReplayResult("other", "key"); ok {
		t.Fatal("foreign replay")
	}
}

func TestDeviceProfilesReplayExpiryAndRollback(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := profiles(t, db)
	problem := apiv1.ProfileCreateResult{Problem: &apiv1.Problem{Status: 400, Code: "invalid"}}
	if _, err := s.CreateResult("t", "key", problem); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.ReplayResult("t", "key"); !ok || !reflect.DeepEqual(got, problem) {
		t.Fatalf("problem replay: %#v %v", got, ok)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(context.Background(), `UPDATE device_profile_replays SET expires=0 WHERE tenant='t' AND key='key'`); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ReplayResult("t", "key"); ok {
		t.Fatal("expired replay")
	}
	p := apiv1.DeviceProfile{ID: "valid"}
	if got, err := s.CreateResult("t", "key", apiv1.ProfileCreateResult{Profile: &p}); err != nil || got.Profile == nil || got.Profile.ID != p.ID {
		t.Fatalf("expired key reuse: %#v %v", got, err)
	}
	bad := apiv1.DeviceProfile{ID: "bad", Observations: json.RawMessage(`not-json`)}
	if _, err := s.CreateResult("t", "bad-key", apiv1.ProfileCreateResult{Profile: &bad}); err == nil {
		t.Fatal("invalid replay JSON accepted")
	}
	if _, ok := s.Get("t", "bad"); ok {
		t.Fatal("profile persisted after replay serialization failure")
	}
}

func TestDeviceProfilesCleanupExpiredDistinctReplay(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := profiles(t, db)
	result := apiv1.ProfileCreateResult{Problem: &apiv1.Problem{Status: 400, Code: "invalid"}}
	for _, key := range []string{"old", "live"} {
		if _, err := s.CreateResult("t", key, result); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `UPDATE device_profile_replays SET expires=0 WHERE tenant='t' AND key='old'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateResult("t", "new", result); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM device_profile_replays WHERE tenant='t' AND key='old'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expired distinct replay remains: %d", count)
	}
	for _, key := range []string{"live", "new"} {
		if got, ok := s.ReplayResult("t", key); !ok || !reflect.DeepEqual(got, result) {
			t.Fatalf("replay %s: %#v %v", key, got, ok)
		}
	}
}

func TestDeviceProfilesCleanupIsBounded(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `INSERT INTO device_profile_replays(tenant,key,body,expires) SELECT 't', 'old-' || n, '{}'::bytea, 0 FROM generate_series(1,105) n`); err != nil {
		t.Fatal(err)
	}
	s := profiles(t, db)
	result := apiv1.ProfileCreateResult{Problem: &apiv1.Problem{Status: 400, Code: "invalid"}}
	if _, err := s.CreateResult("t", "new", result); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM device_profile_replays WHERE expires=0`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 5 {
		t.Fatalf("expired replays remaining after one create: got %d, want 5", count)
	}
	if _, err := s.CreateResult("t", "newer", result); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM device_profile_replays WHERE expires=0`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired replays remaining after second create: %d, %v", count, err)
	}
}

func TestDeviceProfilesConditionalAndConcurrentReplay(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := profiles(t, db)
	p := apiv1.DeviceProfile{ID: "a", Name: "original"}
	if err := s.Create("t", p); err != nil {
		t.Fatal(err)
	}
	changed := p
	changed.Name = "changed"
	if found, matched := s.ReplaceIfMatch("t", p, changed); !found || !matched {
		t.Fatalf("replace %v %v", found, matched)
	}
	if found, matched := s.ReplaceIfMatch("t", p, changed); !found || matched {
		t.Fatalf("stale replace %v %v", found, matched)
	}
	if found, matched := s.ReplaceIfMatch("other", p, changed); found || matched {
		t.Fatalf("foreign replace %v %v", found, matched)
	}
	const n = 12
	var wg sync.WaitGroup
	results := make(chan apiv1.ProfileCreateResult, n)
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := apiv1.DeviceProfile{ID: fmt.Sprintf("new-%d", i)}
			r, e := s.CreateResult("t", "shared", apiv1.ProfileCreateResult{Profile: &p})
			results <- r
			errs <- e
		}(i)
	}
	wg.Wait()
	close(results)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Errorf("concurrent create: %v", e)
		}
	}
	id := ""
	for r := range results {
		if r.Profile == nil {
			t.Error("missing profile")
			continue
		}
		if id == "" {
			id = r.Profile.ID
		}
		if r.Profile.ID != id {
			t.Errorf("different replay: %s vs %s", r.Profile.ID, id)
		}
	}
	if got := s.List("t"); len(got) != 2 {
		t.Fatalf("profiles after concurrent replay: %#v", got)
	}
}

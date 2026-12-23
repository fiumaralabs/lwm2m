package postgres_test

import (
	"os"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestTimeSeriesContract(t *testing.T) {
	if os.Getenv("LWM2M_POSTGRES_TEST_DSN") == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN is unset")
	}
	storetest.TimeSeries(t, func() apiv1.TimeSeriesStore {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db.TimeSeries()
	})
}

func TestTimeSeriesReceipt(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.TimeSeriesReceipt(t, db.TimeSeries())
}

func TestTimeSeriesPruneBoundaryAndIsolation(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := db.TimeSeries()
	at := time.Unix(-1, 999999999).UTC()
	for _, item := range []struct {
		tenant, endpoint, path string
		at                     time.Time
	}{
		{"a", "e", "/1/0/1", at.Add(-time.Nanosecond)},
		{"a", "e", "/1/0/2", at},
		{"b", "e", "/1/0/1", at.Add(-time.Nanosecond)},
		{"a", "f", "/1/0/1", at.Add(-time.Nanosecond)},
	} {
		if err := s.Append(item.tenant, item.endpoint, item.path, item.at, 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PruneTimeSeries("a", "e", at); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		tenant, endpoint, path string
		want                   int
	}{
		{"a", "e", "/1/0/1", 0}, {"a", "e", "/1/0/2", 1},
		{"b", "e", "/1/0/1", 1}, {"a", "f", "/1/0/1", 1},
	} {
		got, err := s.Query(item.tenant, item.endpoint, item.path, at.Add(-time.Second), at)
		if err != nil || len(got) != item.want {
			t.Fatalf("%+v: %#v %v", item, got, err)
		}
	}
}

func TestTimeSeriesReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(123, 456).UTC()
	dup, err := db.TimeSeries().AppendReceipt("a", "e", "/1/0/1", "key", at, uint64(^uint64(0)))
	if err != nil || dup {
		t.Fatalf("append: duplicate=%v err=%v", dup, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dup, err = db.TimeSeries().AppendReceipt("a", "e", "/1/0/1", "key", at, 2)
	if err != nil || !dup {
		t.Fatalf("duplicate after reopen: %v %v", dup, err)
	}
	got, err := db.TimeSeries().Query("a", "e", "/1/0/1", at, at)
	if err != nil || len(got) != 1 || !got[0].T.Equal(at) || got[0].V != uint64(^uint64(0)) {
		t.Fatalf("reopen: %#v %v", got, err)
	}
}

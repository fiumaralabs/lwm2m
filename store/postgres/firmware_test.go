package postgres_test

import (
	"bytes"
	"os"
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestFirmwareContract(t *testing.T) {
	if os.Getenv("LWM2M_POSTGRES_TEST_DSN") == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN is unset")
	}
	storetest.Firmware(t, func() apiv1.FirmwareStore {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db.Firmware()
	})
}

func TestFirmwareContentContract(t *testing.T) {
	if os.Getenv("LWM2M_POSTGRES_TEST_DSN") == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN is unset")
	}
	storetest.FirmwareContent(t, func() apiv1.FirmwareStore {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db.Firmware()
	})
}

func TestFirmwareConcurrentUploads(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := db.Firmware()
	if err := s.Create("a", apiv1.Firmware{ID: "fw", Status: "empty"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan [2]bool, 2)
	for _, data := range [][]byte{[]byte("first"), []byte("second")} {
		wg.Add(1)
		go func(data []byte) {
			defer wg.Done()
			found, conflict := s.PutFirmwareContent("a", "fw", data)
			results <- [2]bool{found, conflict}
		}(data)
	}
	wg.Wait()
	close(results)
	successes, conflicts := 0, 0
	for result := range results {
		if !result[0] {
			t.Fatal("firmware missing during upload")
		}
		if result[1] {
			conflicts++
		} else {
			successes++
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
	}
	f, ok := s.Get("a", "fw")
	data, found := s.GetFirmwareContent("a", "fw")
	if !ok || !found || f.Size != int64(len(data)) {
		t.Fatal("metadata and content disagree")
	}
}

func TestFirmwareReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	s := db.Firmware()
	if err := s.Create("a", apiv1.Firmware{ID: "persist", Status: "empty", Labels: map[string]string{"board": "one"}}); err != nil {
		t.Fatal(err)
	}
	if found, conflict := s.PutFirmwareContent("a", "persist", []byte("firmware")); !found || conflict {
		t.Fatal(found, conflict)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s = db.Firmware()
	f, ok := s.Get("a", "persist")
	if !ok || f.Status != "ready" || f.Labels["board"] != "one" {
		t.Fatalf("metadata after reopen: %+v %v", f, ok)
	}
	b, ok := s.GetFirmwareContent("a", "persist")
	if !ok || !bytes.Equal(b, []byte("firmware")) {
		t.Fatalf("content after reopen: %q %v", b, ok)
	}
}

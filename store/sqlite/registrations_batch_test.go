package sqlite

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
)

func TestRegistrationAddTxBatchBounded(t *testing.T) {
	// Isolate the profile from other tests using registrations concurrently.
	if os.Getenv("LWM2M_BATCH_TEST_CHILD") != "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRegistrationAddTxBatchBounded$", "-test.count=1")
		cmd.Env = append(os.Environ(), "LWM2M_BATCH_TEST_CHILD=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated batch test: %v\n%s", err, output)
		}
		return
	}
	d, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := d.Registrations()
	original := &server.Registration{ID: "original", Endpoint: "device"}
	s.Add(original)
	tx, err := d.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Unrelated goroutines must not affect the batch-specific count.
	noise := make(chan struct{})
	defer close(noise)
	for i := 0; i < 100; i++ {
		go func() { <-noise }()
	}
	for i := 0; i < 1000; i++ {
		_, err = s.AddTx(context.Background(), tx, &server.Registration{ID: fmt.Sprintf("tx-%d", i), Endpoint: "device"})
		if err != nil {
			t.Fatal(err)
		}
	}
	var profile bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&profile, 2); err != nil {
		t.Fatal(err)
	}
	workers := 0
	for _, stack := range strings.Split(profile.String(), "\n\n") {
		if strings.Contains(stack, "created by github.com/fiumaralabs/lwm2m/store/sqlite.(*Registrations).AddTx ") ||
			strings.Contains(stack, "created by github.com/fiumaralabs/lwm2m/store/sqlite.(*Registrations).scheduleReconcile ") {
			workers++
		}
	}
	if workers > 20 {
		t.Fatalf("batch created %d registration goroutines", workers)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.ByEndpoint("device"); !ok || got != original {
		t.Fatal("rollback lost live registration", got)
	}

	for i := 0; i < 100; i++ {
		s.Add(&server.Registration{ID: fmt.Sprintf("live-%d", i), Endpoint: fmt.Sprintf("device-%d", i)})
	}
	tx, err = d.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 0; i < 100; i++ {
		_, err = s.AddTx(context.Background(), tx, &server.Registration{ID: fmt.Sprintf("new-%d", i), Endpoint: fmt.Sprintf("device-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		n := len(s.live)
		s.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("committed batch retained %d live entries, want original only", n)
		}
		runtime.Gosched()
	}
	if got, ok := s.ByEndpoint("device"); !ok || got != original {
		t.Fatal("batch lost unrelated live registration", got)
	}
}

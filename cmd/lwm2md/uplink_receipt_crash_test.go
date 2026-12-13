package main

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

// The child is killed without closing its store or receipt run.
func TestLookupFailureGapSurvivesKilledProducer(t *testing.T) {
	const child = "LWM588_CRASH_DB"
	if path := os.Getenv(child); path != "" {
		ctx := context.Background()
		hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = hook.bindings.OpenRun(ctx); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", sqliteTestDSN(path))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`ALTER TABLE admission_uplink_receipts RENAME TO hidden_uplink_receipts`); err != nil {
			t.Fatal(err)
		}
		id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
		mid := uint16(42)
		at := time.Unix(1600000000, 0).UTC()
		ran := false
		devices, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		st := &admittingRegistrations{hook: hook, Registrations: devices.Registrations()}
		_, err, _ = st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, os.Getenv("LWM588_OPERATION"), at, func() error { ran = true; return nil })
		if err != nil || !ran {
			t.Fatalf("effect=%v err=%v", ran, err)
		}
		if _, err = db.Exec(`ALTER TABLE hidden_uplink_receipts RENAME TO admission_uplink_receipts`); err != nil {
			t.Fatal(err)
		}
		fmt.Println("producer-ready")
		select {}
	}
	for _, operation := range []string{"send", "notify"} {
		t.Run(operation, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "db")
			cmd := exec.Command(os.Args[0], "-test.run=^TestLookupFailureGapSurvivesKilledProducer$")
			cmd.Env = append(os.Environ(), child+"="+path, "LWM588_OPERATION="+operation)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			ready := make(chan string, 1)
			go func() {
				scanner := bufio.NewScanner(stdout)
				if scanner.Scan() {
					ready <- scanner.Text()
				} else {
					ready <- ""
				}
			}()
			select {
			case line := <-ready:
				if line != "producer-ready" {
					t.Fatalf("producer did not reach crash point: %q", line)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("producer did not reach crash point")
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			reopened, err := admission.OpenSQLiteBindingStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if _, err = reopened.OpenRun(context.Background()); err != nil {
				t.Fatal(err)
			}
			assertRecoveredCoverageIncomplete(t, reopened, time.Unix(1600000000, 0).UTC())
		})
	}
}

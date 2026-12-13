package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	modernsqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestPendingGapVisibleHTTP(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	bindings, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer bindings.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	at := time.Now().UTC()
	if _, err = bindings.RecordCompletedUplink(ctx, "default", "id", "", "send", at); err == nil {
		t.Fatal("expected canceled write")
	}
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read", sha256.Sum256([]byte("lwm_test_secret")))))
	if err != nil {
		t.Fatal(err)
	}
	srv, h, executor, dispatcher := newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{}), keys, true, apiv1.NewMemoryBootstrapSessionStore(), nil, &admissionHook{bindings: bindings}, devices)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	r := httptest.NewRequest("GET", fmt.Sprintf("/v1/uplink-receipt-gaps?from=%s&to=%s", at.Add(-time.Second).Format(time.RFC3339Nano), at.Add(time.Second).Format(time.RFC3339Nano)), nil)
	r.Header.Set("Authorization", "Bearer lwm_test_secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "receipt_write_failed") {
		t.Fatalf("pending gap missing: %d %s", w.Code, w.Body.String())
	}
}

func TestHasUplinkFailurePublishesGap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	if _, err := hook.bindings.OpenRun(context.Background()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("DROP TABLE admission_uplink_receipts"); err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "id"}
	mid := uint16(4)
	ran := false
	st := &admittingRegistrations{hook: hook}
	at := time.Now()
	_, err, _ = st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "send", at, func() error { ran = true; return nil })
	gaps, gapErr := hook.bindings.ReceiptGaps(context.Background(), "default", at, at)
	if err != nil || !ran || gapErr != nil || len(gaps) != 1 || gaps[0].Reason != "receipt_lookup_failed" {
		t.Fatalf("effect=%v gaps=%+v error=%v gap error=%v", ran, gaps, err, gapErr)
	}
}

func receiptBusy(err error) bool {
	var sqliteErr *modernsqlite.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == sqlite3.SQLITE_BUSY
}

// A schema migration can fail immediately on a read-to-write lock upgrade,
// even with a busy timeout. Retry only SQLite contention within the poll budget.
func openReceiptStore(path string, deadline time.Time) (*sqlite.Devices, error) {
	for {
		d, err := sqlite.Open(path)
		if err == nil || !receiptBusy(err) || !time.Now().Before(deadline) {
			return d, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestReceiptPollWaitsForSQLiteWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	store, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	writer, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	conn, err := writer.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, err := conn.ExecContext(context.Background(), "ROLLBACK")
		released <- err
	}()
	store, err = openReceiptStore(path, time.Now().Add(3*time.Second))
	if releaseErr := <-released; releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if err != nil {
		t.Fatalf("open while writer held lock: %v", err)
	}
	store.Close()
}

func TestReceiptPollOpenErrors(t *testing.T) {
	t.Run("non-busy", func(t *testing.T) {
		_, err := openReceiptStore(filepath.Join(t.TempDir(), "missing", "db"), time.Now().Add(time.Second))
		if err == nil || receiptBusy(err) {
			t.Fatalf("expected non-busy error, got %v", err)
		}
	})
	t.Run("busy deadline", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "db")
		store, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		store.Close()
		db, err := sql.Open("sqlite", sqliteTestDSN(path))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err = db.Exec("BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		defer db.Exec("ROLLBACK")
		_, err = openReceiptStore(path, time.Now())
		if !receiptBusy(err) {
			t.Fatalf("expected busy error after deadline, got %v", err)
		}
	})
}

func TestDaemonReceiptRunCrashAndCleanShutdown(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "daemon")
	path := filepath.Join(dir, "db")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	start := func() *exec.Cmd {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		l.Close()
		c := exec.Command(bin, "-store=sqlite:"+path, "-registration-store=sqlite", "-http="+addr, "-coap=127.0.0.1:0", "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=", "-admission-url=https://example.com/v1/admission-decisions", "-admission-request-key-ref=TEST_REQUEST", "-admission-response-key-ref=TEST_RESPONSE")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if c.ProcessState == nil {
				_ = c.Process.Kill()
				_ = c.Wait()
			}
		})
		client := http.Client{Timeout: 100 * time.Millisecond}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			resp, e := client.Get("http://" + addr + "/healthz")
			if e == nil {
				resp.Body.Close()
				return c
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("daemon did not start")
		return nil
	}
	before := time.Now().Add(-time.Second)
	first := start()
	var saved time.Time
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		d, err := openReceiptStore(path, deadline)
		if err != nil {
			t.Fatal(err)
		}
		_, saved, err = d.UplinkWatermark(context.Background())
		d.Close()
		if err != nil {
			if receiptBusy(err) {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			t.Fatal(err)
		}
		if !saved.IsZero() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if saved.IsZero() {
		t.Fatal("watermark not persisted before kill")
	}
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait()
	d, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_, recovered, err := d.UplinkWatermark(context.Background())
	d.Close()
	if err != nil || recovered.Before(saved) {
		t.Fatalf("watermark after kill = %v, before = %v, error %v", recovered, saved, err)
	}
	second := start()
	if err := second.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := second.Wait(); err != nil {
		t.Fatal(err)
	}
	third := start()
	if err := third.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := third.Wait(); err != nil {
		t.Fatal(err)
	}
	bindings, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer bindings.Close()
	gaps, err := bindings.ReceiptGaps(context.Background(), "default", before, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(gaps) != 1 || gaps[0].Reason != "unclean_shutdown" {
		t.Fatalf("want one crash gap and no clean shutdown gap: %+v", gaps)
	}
}

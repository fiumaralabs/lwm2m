package main

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/internal/receipttesthook"
	"github.com/fiumaralabs/lwm2m/server"
)

func TestNotifyGapBeforeCommitSnapshotRestart(t *testing.T) {
	testNotifyGapParkedCommitRestart(t, true)
}
func TestNotifyGapAfterCommitSnapshotRestart(t *testing.T) {
	testNotifyGapParkedCommitRestart(t, false)
}

func testNotifyGapParkedCommitRestart(t *testing.T, before bool) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hook.bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	if err := hook.bindings.GrandfatherIdentities(ctx, "default", []string{"commit-id"}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour).UTC()
	effectEntered, effectRelease := make(chan struct{}), make(chan struct{})
	var releaseEffect sync.Once
	defer releaseEffect.Do(func() { close(effectRelease) })
	producerDone := make(chan error, 1)
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := &admittingRegistrations{hook: hook}
	go func() {
		_, err, _ := st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{}, "notify", at, func() error { close(effectEntered); <-effectRelease; return errors.New("partial effect") })
		producerDone <- err
	}()
	select {
	case <-effectEntered:
	case err := <-producerDone:
		t.Fatalf("producer did not reach effect: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("producer did not reach effect")
	}
	parked, release := make(chan struct{}), make(chan struct{})
	receipttesthook.AfterReceiptCommit = func() { close(parked); <-release }
	var releaseCommit sync.Once
	commitDone := make(chan error, 1)
	started := false
	defer func() {
		releaseCommit.Do(func() { close(release) })
		if started {
			<-commitDone
		}
		receipttesthook.AfterReceiptCommit = nil
		hook.Close()
	}()
	if before {
		releaseEffect.Do(func() { close(effectRelease) })
		if err := <-producerDone; err != nil {
			t.Fatal(err)
		}
		if !hook.bindings.HasPendingReceiptGaps() {
			t.Fatal("gap not published before snapshot")
		}
	}
	started = true
	go func() {
		_, err := hook.bindings.RecordCompletedUplink(ctx, "default", "commit-id", "", "send", at.Add(time.Minute))
		commitDone <- err
	}()
	select {
	case <-parked:
	case err := <-commitDone:
		started = false
		t.Fatalf("commit did not reach hook: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("commit did not reach hook")
	}
	if !before {
		releaseEffect.Do(func() { close(effectRelease) })
		if err := <-producerDone; err == nil {
			t.Fatal("expected producer's bounded gap publication to time out")
		}
	}
	if !hook.bindings.HasPendingReceiptGaps() && !before {
		t.Fatal("late gap not published")
	}
	if err := hook.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := reopened.ReceiptGaps(ctx, "default", at, at)
	if err != nil {
		t.Fatal(err)
	}
	want := "unclean_shutdown"
	if before {
		want = "effect_failed"
	}
	found := false
	for _, gap := range gaps {
		if gap.Reason == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing %s after restart: %+v", want, gaps)
	}
	assertRecoveredCoverageIncomplete(t, reopened, at)
}

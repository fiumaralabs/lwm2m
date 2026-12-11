package admission_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

func TestReceiptCoverageUncleanRestartAfterClockRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "receipts.db")
	s, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	// Ingress clock previously advanced; stays clamped after wall clock rollback. Pending gap lost in a crash.
	accepted := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := s.MarkPendingReceiptGap(ctx, "default", accepted, accepted, "effect_failed"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := s.ReceiptGaps(ctx, "default", accepted, accepted)
	if err != nil {
		t.Fatal(err)
	}
	if len(gaps) == 0 {
		t.Fatal("unclean restart lost a pending receipt gap beyond the rolled-back wall clock")
	}
}

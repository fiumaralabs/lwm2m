package sqlite_test

import (
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"path/filepath"
	"testing"
)

func TestOSCORESequences(t *testing.T) {
	storetest.OSCORESequences(t, func(t *testing.T) oscore.SequenceStore {
		db, err := sqlite.Open(filepath.Join(t.TempDir(), "oscore.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	})
}

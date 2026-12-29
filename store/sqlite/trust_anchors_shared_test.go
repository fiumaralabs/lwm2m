package sqlite_test

import (
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"path/filepath"
	"testing"
)

func TestTrustAnchorsSharedContract(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	storetest.TrustAnchors(t, db.TrustAnchors(3), func() apiv1.TrustAnchorStore {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		db, err = sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return db.TrustAnchors(3)
	})
}

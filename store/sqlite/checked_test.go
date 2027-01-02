package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestCheckedLookups(t *testing.T) {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	storetest.CheckedLookups(t, sqlite.OSCORECredentials(d), d.Webhooks(), d.TrustAnchors(0), d.Close)
}

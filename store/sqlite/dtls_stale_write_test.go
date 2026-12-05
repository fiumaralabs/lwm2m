package sqlite_test

import (
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"path/filepath"
	"testing"
)

func TestDTLSStaleWrite(t *testing.T) {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	storetest.DTLSStaleWrite(t, d, d.Security(), d.DTLSSessions())
	storetest.DTLSBoundOwner(t, d, d.Security(), d.DTLSSessions())
}

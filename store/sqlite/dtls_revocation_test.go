package sqlite_test

import (
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"path/filepath"
	"testing"
)

func TestDTLSRevocation(t *testing.T) {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	storetest.DTLSRevocation(t, d, d.Security(), d.DTLSSessions())
}

func TestDTLSStaleWrite(t *testing.T) {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	storetest.DTLSStaleWrite(t, d, d.Security(), d.DTLSSessions())
}

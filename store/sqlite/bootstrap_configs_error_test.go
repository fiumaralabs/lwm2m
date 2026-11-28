package sqlite

import (
	"path/filepath"
	"testing"
)

func TestBootstrapConfigReadFailure(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	configs := d.BootstrapConfigs()
	if _, ok, err := configs.GetWithError("missing"); err != nil || ok {
		t.Fatalf("missing: %v %v", ok, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := configs.GetWithError("pump"); err == nil || ok {
		t.Fatalf("closed database: %v %v", ok, err)
	}
	if _, ok := configs.Get("pump"); ok {
		t.Fatal("legacy Get found config after database closed")
	}
}

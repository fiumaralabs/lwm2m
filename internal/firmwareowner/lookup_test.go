package firmwareowner_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/internal/firmwareowner"
)

func TestLookup(t *testing.T) {
	s := apiv1.NewMemoryFirmwareStore()
	for _, v := range []struct{ tenant, id string }{{"a", "fw_a"}, {"b", "fw_b"}} {
		if err := s.Create(v.tenant, apiv1.Firmware{ID: v.id, Name: "same"}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(path, want string, wantOK bool) {
		t.Helper()
		got, ok := firmwareowner.Lookup(s, path)
		if got != want || ok != wantOK {
			t.Errorf("Lookup(%q) = %q, %v; want %q, %v", path, got, ok, want, wantOK)
		}
	}
	check("/fw/fw_a", "a", true)
	check("/fw/fw_b", "b", true)
	check("/fw/missing", "", false)
	check("/fw_a", "", false)
	check("/fw/fw_a/extra", "", false)
	check("/fw/../fw_a", "", false)
	name := "changed"
	if _, ok := s.Patch("a", "fw_a", apiv1.FirmwarePatch{Name: &name}); !ok {
		t.Fatal("patch failed")
	}
	check("/fw/fw_a", "a", true)
	if found, _ := s.Delete("a", "fw_a"); !found {
		t.Fatal("delete failed")
	}
	check("/fw/fw_a", "", false)
}

func TestLookupDuplicateIDsFailClosed(t *testing.T) {
	s := apiv1.NewMemoryFirmwareStore()
	for _, tenant := range []string{"a", "b"} {
		if err := s.Create(tenant, apiv1.Firmware{ID: "shared"}); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok := firmwareowner.Lookup(s, "/fw/shared"); ok || got != "" {
		t.Fatalf("ambiguous owner = %q, %v", got, ok)
	}
	if found, _ := s.Delete("b", "shared"); !found {
		t.Fatal("delete failed")
	}
	if got, ok := firmwareowner.Lookup(s, "/fw/shared"); !ok || got != "a" {
		t.Fatalf("remaining owner = %q, %v", got, ok)
	}
}

func TestLookupUnsupportedStoreFailsClosed(t *testing.T) {
	if got, ok := firmwareowner.Lookup(struct{}{}, "/fw/fw_a"); ok || got != "" {
		t.Fatalf("unsupported owner = %q, %v", got, ok)
	}
}

package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/internal/firmwareowner"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestFirmwareOwnerContract(t *testing.T) {
	factories := map[string]func(*testing.T) apiv1.FirmwareStore{
		"memory": func(*testing.T) apiv1.FirmwareStore { return apiv1.NewMemoryFirmwareStore() },
		"sqlite": func(t *testing.T) apiv1.FirmwareStore {
			d, err := sqlite.Open(filepath.Join(t.TempDir(), "firmware.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := d.Close(); err != nil {
					t.Error(err)
				}
			})
			return d.Firmware()
		},
	}
	cases := []struct {
		name    string
		tenants []string
		want    string
		ok      bool
	}{
		{"absent", nil, "", false},
		{"unique", []string{"tenant-a"}, "tenant-a", true},
		{"empty-tenant", []string{""}, "", false},
		{"ambiguous", []string{"tenant-a", "tenant-b"}, "", false},
		{"empty-and-named", []string{"", "tenant-a"}, "", false},
	}
	for name, fresh := range factories {
		t.Run(name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					s := fresh(t)
					for _, tenant := range tc.tenants {
						if err := s.Create(tenant, apiv1.Firmware{ID: "image"}); err != nil {
							t.Fatal(err)
						}
					}
					owners, ok := s.(interface{ FirmwareOwner(string) (string, bool) })
					if !ok {
						t.Fatal("store does not implement FirmwareOwner")
					}
					got, found := owners.FirmwareOwner("image")
					if got != tc.want || found != tc.ok {
						t.Fatalf("FirmwareOwner = (%q, %v), want (%q, %v)", got, found, tc.want, tc.ok)
					}
				})
			}
		})
	}
}

func TestFirmwareOwnerLookupReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "firmware.db")
	d, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Firmware().Create("tenant-a", apiv1.Firmware{ID: "image"}); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		got, ok := firmwareowner.Lookup(d.Firmware(), "/fw/image")
		if got != "tenant-a" || !ok {
			t.Fatalf("Lookup = (%q, %v), want tenant-a, true", got, ok)
		}
	}
	check()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	check()
}

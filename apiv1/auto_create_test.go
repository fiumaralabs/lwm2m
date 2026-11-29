package apiv1

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

func TestAutoCreateDeviceEvents(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		enabled, existing, full bool
		profile                 string
	}{
		{name: "disabled"}, {name: "enabled", enabled: true, profile: "sensor"},
		{name: "empty-profile", enabled: true}, {name: "existing", enabled: true, existing: true, profile: "sensor"},
		{name: "limit", enabled: true, full: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			devices := &memory.Devices{}
			settings := &memory.Settings{}
			if tc.enabled {
				patch := fmt.Sprintf(`{"registration":{"autoCreateDevices":true,"defaultProfile":%q}}`, tc.profile)
				if _, err := settings.Patch("tenant-a", []byte(patch), store.WebhookMatch{}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.existing {
				if _, err := devices.Create("tenant-a", store.Device{Endpoint: "ep", Profile: "original", Labels: map[string]string{"owner": "manual"}}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.full {
				if _, err := devices.Create("tenant-a", store.Device{Endpoint: "other"}); err != nil {
					t.Fatal(err)
				}
			}
			tenants := NewMemoryTenantStore()
			tenants.Create(Tenant{ID: "tenant-a", Limits: TenantLimits{Devices: 1}})
			o := Options{Devices: devices, Settings: settings, limits: &tenantLimiter{tenants: tenants}}
			events := o.deviceEventsAdapter("tenant-a")
			now := time.Now()
			events(server.Registered{Registration: &server.Registration{Endpoint: "ep", LastUpdate: now}})
			d, err := devices.Get("tenant-a", "ep")
			if !tc.enabled || tc.full {
				if !errors.Is(err, store.ErrDeviceNotFound) {
					t.Fatalf("unexpected device: %+v %v", d, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.existing {
				if d.Profile != "original" || d.Labels["owner"] != "manual" || len(d.Labels) != 1 {
					t.Fatalf("modified existing: %+v", d)
				}
			} else if d.Profile != tc.profile || d.Labels["provisioning"] != "auto" {
				t.Fatalf("wrong metadata: %+v", d)
			}
			if d.LastSeenAt == nil || !d.LastSeenAt.Equal(now) {
				t.Fatalf("presence not recorded: %+v", d)
			}
			if _, err := devices.Get("default", "ep"); !errors.Is(err, store.ErrDeviceNotFound) {
				t.Fatalf("tenant leak: %v", err)
			}
		})
	}
}

func TestAutoCreateConcurrentLimit(t *testing.T) {
	devices := &memory.Devices{}
	settings := &memory.Settings{}
	if _, err := settings.Patch("default", []byte(`{"registration":{"autoCreateDevices":true}}`), store.WebhookMatch{}); err != nil {
		t.Fatal(err)
	}
	tenants := NewMemoryTenantStore()
	tenants.Update("default", func(t *Tenant) bool { t.Limits.Devices = 1; return true })
	o := Options{Devices: devices, Settings: settings, limits: &tenantLimiter{tenants: tenants}}
	events := o.deviceEventsAdapter("default")
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			events(server.Registered{Registration: &server.Registration{Endpoint: fmt.Sprint(i), LastUpdate: time.Now()}})
		}(i)
	}
	wg.Wait()
	items, _, err := devices.List("default", store.DeviceFilter{}, "", 500)
	if err != nil || len(items) != 1 {
		t.Fatalf("limit violated: %d %v", len(items), err)
	}
}

func TestAutoCreateSharesHTTPAdmission(t *testing.T) {
	for attempt := 0; attempt < 20; attempt++ {
		devices := &memory.Devices{}
		settings := &memory.Settings{}
		if _, err := settings.Patch("default", []byte(`{"registration":{"autoCreateDevices":true}}`), store.WebhookMatch{}); err != nil {
			t.Fatal(err)
		}
		keys, err := LoadKeys(strings.NewReader(fmt.Sprintf("key_platform sha256:%x platform\nkey_admin sha256:%x admin", sha256.Sum256([]byte("lwm_platform_test")), sha256.Sum256([]byte("lwm_admin_test")))))
		if err != nil {
			t.Fatal(err)
		}
		h, events := NewWithDeviceEvents(Options{Keys: keys, Devices: devices, Settings: settings})
		if w := keyRequest(h, "PATCH", "/v1/tenants/default", "lwm_platform_test", `{"limits":{"devices":1}}`); w.Code != 200 {
			t.Fatal(w.Body)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			events(server.Registered{Registration: &server.Registration{Endpoint: "auto", LastUpdate: time.Now()}})
		}()
		go func() {
			defer wg.Done()
			<-start
			w := keyRequest(h, "POST", "/v1/devices", "lwm_admin_test", `{"endpoint":"manual"}`)
			if w.Code != 201 && w.Code != 429 {
				t.Errorf("post: %d %s", w.Code, w.Body)
			}
		}()
		close(start)
		wg.Wait()
		items, _, err := devices.List("default", store.DeviceFilter{}, "", 500)
		if err != nil || len(items) != 1 {
			t.Fatalf("admission: %d %v", len(items), err)
		}
	}
}

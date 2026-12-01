package apiv1_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

type mixedDeviceStore interface {
	store.Devices
	PutCredentialSet(string, string, server.SecurityInfo, oscore.Params) (bool, error)
}

func TestMixedCredentialPutRacesDeviceDelete(t *testing.T) {
	for _, kind := range []string{"memory", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			var devices mixedDeviceStore
			var security server.SecurityStore
			var contexts store.OSCORECredentials
			if kind == "memory" {
				d := &memory.Devices{}
				devices, security, contexts = d, d.Security(), d.OSCORECredentials()
			} else {
				d, err := sqlite.Open(filepath.Join(t.TempDir(), "devices.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = d.Close() })
				devices, security, contexts = d, d.Security(), sqlite.OSCORECredentials(d)
			}
			for i := 0; i < 50; i++ {
				ep := fmt.Sprintf("pump-%d", i)
				if _, err := devices.Create("default", store.Device{Endpoint: ep}); err != nil {
					t.Fatal(err)
				}
				sec := server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: []byte("0123456789abcdef")}
				params := oscore.Params{MasterSecret: []byte(fmt.Sprintf("%016d", i)), SenderID: []byte{1}, RecipientID: []byte{byte(i + 2)}}
				if _, err := devices.PutCredentialSet("default", ep, sec, params); err != nil {
					t.Fatal(err)
				}
				if err := devices.Delete("other-tenant", ep); !errors.Is(err, store.ErrDeviceNotFound) {
					t.Fatalf("wrong tenant delete: %v", err)
				}
				if _, ok := security.ByEndpoint(ep); !ok {
					t.Fatal("wrong tenant delete revoked PSK")
				}
				if _, ok := contexts.Get("default", ep); !ok {
					t.Fatal("wrong tenant delete revoked OSCORE")
				}
				if i == 0 {
					if _, err := devices.Create("other-tenant", store.Device{Endpoint: ep}); err != nil {
						t.Fatal(err)
					}
					if err := devices.Delete("other-tenant", ep); err == nil {
						t.Fatal("ambiguous endpoint deletion must fail closed")
					}
					if _, ok := security.ByEndpoint(ep); !ok {
						t.Fatal("ambiguous deletion revoked another tenant's PSK")
					}
					// Use a fresh endpoint for the delete race.
					continue
				}
				start := make(chan struct{})
				putResult, deleteResult := make(chan error, 1), make(chan error, 1)
				go func() { <-start; _, err := devices.PutCredentialSet("default", ep, sec, params); putResult <- err }()
				go func() { <-start; deleteResult <- devices.Delete("default", ep) }()
				close(start)
				if err := <-putResult; err != nil && !errors.Is(err, store.ErrDeviceNotFound) {
					t.Fatalf("iteration %d put: %v", i, err)
				}
				if err := <-deleteResult; err != nil {
					t.Fatalf("iteration %d delete: %v", i, err)
				}
				if _, err := devices.Get("default", ep); !errors.Is(err, store.ErrDeviceNotFound) {
					t.Fatalf("device remains: %v", err)
				}
				if _, ok := security.ByEndpoint(ep); ok {
					t.Fatalf("iteration %d: PSK remains", i)
				}
				if _, ok := contexts.Get("default", ep); ok {
					t.Fatalf("iteration %d: OSCORE remains", i)
				}
				if _, err := devices.PutCredentialSet("default", ep, sec, params); !errors.Is(err, store.ErrDeviceNotFound) {
					t.Fatalf("post-delete put: %v", err)
				}
			}
		})
	}
}

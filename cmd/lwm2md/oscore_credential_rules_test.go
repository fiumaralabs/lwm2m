package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

// With the stores of the daemon, a change of the OSCORE credential counts from
// its commit, before anything removes the context or the registration.
func TestDaemonOSCORECredentialChangeCountsFromCommit(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ep := fmt.Sprintf("rules-%d-%d", os.Getpid(), time.Now().UnixNano())
			sid := make([]byte, 7) // unique in a shared database
			_, _ = rand.Read(sid)
			var devices store.Devices
			var credentials store.OSCORECredentials
			var configure func(*coap.Binding)
			if backend == "sqlite" {
				d, err := sqlite.Open(filepath.Join(t.TempDir(), "devices.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				devices, credentials = d, sqlite.OSCORECredentials(d)
				configure = func(b *coap.Binding) { configureDaemonOSCORE(b, d) }
			} else {
				dsn := os.Getenv("LWM2M_POSTGRES_TEST_DSN")
				if dsn == "" {
					t.Skip("LWM2M_POSTGRES_TEST_DSN not set")
				}
				db, err := postgres.OpenDB(dsn)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				d := &postgresDevices{Devices: db.Devices(), db: db}
				devices, credentials = d, db.OSCORECredentials()
				configure = func(b *coap.Binding) { configurePostgresDaemonOSCORE(b, d) }
			}
			s := server.New(server.Config{RequestTimeout: 5 * time.Second})
			defer s.Close()
			b := coap.New(s)
			defer b.Close()
			configure(b)
			addr, err := b.ListenUDP("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if _, err := devices.Create("default", store.Device{Endpoint: ep}); err != nil {
				t.Fatal(err)
			}
			defer devices.Delete("default", ep)

			plain := testclient.New(testclient.Config{Endpoint: ep})
			if err := plain.Dial(addr.String()); err != nil {
				t.Fatal(err)
			}
			defer plain.Close()
			wantPlain := func(want string) {
				t.Helper()
				r, err := plain.Update(ctx, nil, nil)
				if err != nil || server.CodeString(r.Code) != want {
					t.Fatalf("plain Update: %+v %v, want %s", r, err, want)
				}
			}
			if r, err := plain.Register(ctx); err != nil || server.CodeString(r.Code) != "2.01" {
				t.Fatal(r, err)
			}
			wantPlain("2.04")
			cp := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: sid, RecipientID: []byte("srv")}
			if _, err := credentials.Put("default", ep, cp.Reverse()); err != nil {
				t.Fatal(err)
			}
			wantPlain("4.01")

			octx, err := oscore.New(cp)
			if err != nil {
				t.Fatal(err)
			}
			c := testclient.NewOSCORE(testclient.Config{Endpoint: ep}, octx)
			if err := c.Dial(addr.String()); err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			r, err := c.Register(ctx)
			if err != nil || server.CodeString(r.Code) != "2.01" || !r.Protected {
				t.Fatalf("protected Register: %+v %v", r, err)
			}
			c.SetLocation(r.Location[1])
			if r, err = c.Update(ctx, nil); err != nil || server.CodeString(r.Code) != "2.04" {
				t.Fatalf("protected Update: %+v %v", r, err)
			}
			if !credentials.Delete("default", ep) {
				t.Fatal("credential not deleted")
			}
			if r, err = c.Update(ctx, nil); err != nil || server.CodeString(r.Code) != "4.01" {
				t.Fatalf("Update with the deleted credential: %+v %v, want 4.01", r, err)
			}

			// Deleting the device deletes its credential too.
			if _, err := credentials.Put("default", ep, cp.Reverse()); err != nil {
				t.Fatal(err)
			}
			if r, err = c.Register(ctx); err != nil || server.CodeString(r.Code) != "2.01" {
				t.Fatalf("Register with the credential stored again: %+v %v", r, err)
			}
			if err := devices.Delete("default", ep); err != nil {
				t.Fatal(err)
			}
			if r, err = c.Register(ctx); err != nil || server.CodeString(r.Code) != "4.01" {
				t.Fatalf("Register of a deleted device: %+v %v, want 4.01", r, err)
			}
		})
	}
}

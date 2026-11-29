package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func TestAutoCreateRegistrationDaemon(t *testing.T) {
	for _, kind := range []string{"memory", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			var devices store.Devices = &memory.Devices{}
			path := filepath.Join(t.TempDir(), "devices.db")
			if kind == "sqlite" {
				d, err := sqlite.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				devices = d
			}
			const token = "lwm_auto_synthetic"
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_auto sha256:%x admin", sha256.Sum256([]byte(token)))))
			if err != nil {
				t.Fatal(err)
			}
			registered := make(chan struct{}, 1)
			srv, handler, executor, dispatcher := newDaemon(server.Config{OnEvent: func(e server.Event) {
				if _, ok := e.(server.Registered); ok {
					registered <- struct{}{}
				}
			}}, leshanapi.New(leshanapi.Options{}), keys, devices)
			request := func(method, path, body string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("Content-Type", "application/merge-patch+json")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w
			}
			w := request("PATCH", "/v1/settings", `{"registration":{"autoCreateDevices":true,"defaultProfile":"sensor"}}`)
			if w.Code != http.StatusOK {
				t.Fatalf("settings: %d %s", w.Code, w.Body)
			}
			binding := coap.New(srv)
			addr, err := binding.ListenUDP("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			client := testclient.New(testclient.Config{Endpoint: "auto-device"})
			defer client.Close()
			if err := client.Dial(addr.String()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if res, err := client.Register(ctx); err != nil || res.Code != 65 {
				t.Fatalf("register: %v %v", res, err)
			}
			select {
			case <-registered:
			case <-ctx.Done():
				t.Fatal("registration event timed out")
			}
			w = request("GET", "/v1/devices/auto-device", "")
			if w.Code != 200 {
				t.Errorf("GET auto-created device: %d %s", w.Code, w.Body)
			} else {
				var d store.Device
				if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.Profile != "sensor" || d.Labels["provisioning"] != "auto" {
					t.Errorf("device: %+v %v", d, err)
				}
			}
			binding.Close()
			executor.Close()
			dispatcher.Close()
			srv.Close()
			if kind == "sqlite" {
				devices.(*sqlite.Devices).Close()
				reopened, err := sqlite.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				srv2, handler2, executor2, dispatcher2 := newDaemon(server.Config{}, leshanapi.New(leshanapi.Options{}), keys, reopened)
				defer srv2.Close()
				defer executor2.Close()
				defer dispatcher2.Close()
				handler = handler2
				w = request("GET", "/v1/devices/auto-device", "")
				if w.Code != http.StatusOK {
					t.Errorf("device after daemon restart: %d %s", w.Code, w.Body)
				}
			}
		})
	}
}

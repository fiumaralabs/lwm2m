package main

import (
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	_ "modernc.org/sqlite"
)

// The before043 fixture is an empty database made by sqlite.Open at a71a8e49,
// the parent of migration 043. It includes 031 registrations; 043 and later
// unnumbered additions are absent. Both schemas report user_version 23.
// The version6 fixture predates the security updated_at migration and contains
// every requested record type available at that version; registrations arrived later.
func TestSQLiteUpgradeRollbackDrill(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if b, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, b)
	}
	const token = "lwm_upgrade_synthetic"
	keys := filepath.Join(dir, "keys")
	if err := os.WriteFile(keys, []byte(fmt.Sprintf("key_upgrade sha256:%x admin,devices:read,credentials:write", sha256.Sum256([]byte(token)))), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"version1", "version6", "before043"} {
		later := name == "before043"
		populated := name != "version1"
		t.Run(name, func(t *testing.T) {
			source, backup, restored := filepath.Join(dir, name+".db"), filepath.Join(dir, name+"-backup.db"), filepath.Join(dir, name+"-restored.db")
			if later {
				f, err := os.Open("testdata/upgrade_schema_a71a8e49.db.gz")
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				z, err := gzip.NewReader(f)
				if err != nil {
					t.Fatal(err)
				}
				defer z.Close()
				out, err := os.Create(source)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = io.Copy(out, z); err != nil {
					t.Fatal(err)
				}
				if err = out.Close(); err != nil {
					t.Fatal(err)
				}
			}
			db, err := sql.Open("sqlite", source)
			if err != nil {
				t.Fatal(err)
			}
			mustExec := func(q string, args ...any) {
				t.Helper()
				if _, err := db.Exec(q, args...); err != nil {
					t.Fatalf("seed: %v", err)
				}
			}
			if !later {
				files := []string{"001_devices.sql"}
				if populated {
					files = append(files, "002_operations.sql", "003_events.sql", "004_webhooks_settings.sql", "005_api_keys.sql", "006_security.sql")
				}
				for _, file := range files {
					ddl, err := os.ReadFile(filepath.Join("../../store/sqlite", file))
					if err != nil {
						t.Fatal(err)
					}
					mustExec(string(ddl))
				}
			}
			now := time.Now().UTC().Truncate(time.Second)
			device := fmt.Sprintf(`{"endpoint":"pump","name":"upgrade-pump","createdAt":%q,"updatedAt":%q,"profile":""}`, now.Format(time.RFC3339), now.Format(time.RFC3339))
			mustExec("INSERT INTO devices(tenant,endpoint,payload) VALUES(?,?,?)", "default", "pump", device)
			queries := []string{"SELECT tenant,endpoint,payload,last_seen FROM devices WHERE endpoint='pump'"}
			if later {
				reg, err := json.Marshal(struct {
					Registration server.Registration
					Token        string
				}{server.Registration{ID: "reg-upgrade", Endpoint: "pump", Version: "1.2", Binding: "U", RegisteredAt: now, LastUpdate: now}, "fixture-token"})
				if err != nil {
					t.Fatal(err)
				}
				mustExec("INSERT INTO registrations(id,endpoint,payload) VALUES(?,?,?)", "reg-upgrade", "pump", reg)
				queries = append(queries, "SELECT id,endpoint,hex(payload) FROM registrations")
			}
			if populated {
				if later {
					mustExec("INSERT INTO security(endpoint,psk_identity,psk_key,x509,updated_at) VALUES(?,?,?,?,?)", "pump", "upgrade-identity", []byte("0123456789abcdef"), 0, now.Format(time.RFC3339Nano))
				} else {
					mustExec("INSERT INTO security(endpoint,psk_identity,psk_key,x509) VALUES(?,?,?,?)", "pump", "upgrade-identity", []byte("0123456789abcdef"), 0)
				}
				op := operations.Operation{ID: "op_upgrade", Tenant: "default", Device: "pump", Type: "read", Status: operations.Succeeded, Request: json.RawMessage(`{"paths":["/3/0/0"]}`), CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
				body, err := json.Marshal(op)
				if err != nil {
					t.Fatal(err)
				}
				mustExec("INSERT INTO operations(tenant,id,device,status,seq,body) VALUES(?,?,?,?,?,?)", "default", op.ID, op.Device, op.Status, now.UnixNano(), string(body))
				event := store.Event{SpecVersion: "1.0", ID: "evt_upgrade", Source: "/tenants/default", Type: "lwm2m.device.created", Time: now, Subject: "pump", DataContentType: "application/json", Sequence: "000000000000000001"}
				body, err = json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				mustExec("INSERT INTO event_heads(tenant,sequence) VALUES(?,?)", "default", 1)
				mustExec("INSERT INTO events(tenant,sequence,type,device,stamp,body,data) VALUES(?,?,?,?,?,?,?)", "default", 1, event.Type, "pump", now.UnixNano(), string(body), []byte(`{"marker":"upgrade-event"}`))
				key := store.APIKey{KeyMetadata: store.KeyMetadata{ID: "key_fixture", Name: "upgrade-key", Scopes: []string{"devices:read"}, CreatedAt: now}, Tenant: "default"}
				body, err = json.Marshal(key)
				if err != nil {
					t.Fatal(err)
				}
				mustExec("INSERT INTO api_keys(id,tenant,body) VALUES(?,?,?)", key.ID, key.Tenant, body)
				securityQuery := "SELECT endpoint,psk_identity,hex(psk_key),x509 FROM security"
				if later {
					securityQuery = "SELECT endpoint,psk_identity,hex(psk_key),x509,updated_at FROM security"
				}
				queries = append(queries, securityQuery, "SELECT tenant,id,device,status,seq,body FROM operations", "SELECT tenant,sequence,type,device,stamp,body,hex(data) FROM events", "SELECT id,tenant,hex(body) FROM api_keys")
			}
			version := 1
			if populated {
				version = 6
			}
			if later {
				version = 23
			}
			snapshot := func(db *sql.DB, old bool) []string {
				t.Helper()
				wantVersion := 23
				if old {
					wantVersion = version
				}
				var v, registrations, receipts int
				if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != wantVersion {
					t.Fatalf("version=%d want %d: %v", v, wantVersion, err)
				}
				if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='registrations'").Scan(&registrations); err != nil {
					t.Fatal(err)
				}
				if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='observation_receipts'").Scan(&receipts); err != nil {
					t.Fatal(err)
				}
				if (receipts == 0) != old || (registrations == 1) != (later || !old) {
					t.Fatalf("schema registrations=%d receipts=%d old=%t", registrations, receipts, old)
				}
				var result []string
				for _, q := range queries {
					rows, err := db.Query(q)
					if err != nil {
						t.Fatal(err)
					}
					cols, err := rows.Columns()
					if err != nil {
						t.Fatal(err)
					}
					n := 0
					for rows.Next() {
						values := make([]any, len(cols))
						ptr := make([]any, len(cols))
						for i := range values {
							ptr[i] = &values[i]
						}
						if err := rows.Scan(ptr...); err != nil {
							t.Fatal(err)
						}
						result = append(result, fmt.Sprint(values))
						n++
					}
					if err := rows.Err(); err != nil {
						t.Fatal(err)
					}
					rows.Close()
					if n != 1 {
						t.Fatalf("query %s returned %d rows", q, n)
					}
				}
				return result
			}
			before := snapshot(db, true)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if b, err := exec.Command(binary, "backup", "-store", source, "-out", backup).CombinedOutput(); err != nil {
				t.Fatalf("backup: %v: %s", err, b)
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := listener.Addr().String()
			listener.Close()
			packet, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			coap := packet.LocalAddr().String()
			packet.Close()
			cmd := exec.Command(binary, "-store=sqlite:"+source, "-registration-store=sqlite", "-http="+addr, "-api-keys="+keys, "-coap="+coap, "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
			log, err := os.CreateTemp(dir, "daemon-log")
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			cmd.Stdout = log
			cmd.Stderr = log
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			}()
			client := &http.Client{Timeout: time.Second}
			defer client.CloseIdleConnections()
			ready := false
			for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				r, e := client.Get("http://" + addr + "/readyz")
				if e == nil {
					r.Body.Close()
					if r.StatusCode == 200 {
						ready = true
						break
					}
				}
			}
			if !ready {
				b, _ := os.ReadFile(log.Name())
				t.Fatalf("not ready: %s", b)
			}
			get := func(path, marker string) {
				t.Helper()
				req, err := http.NewRequest("GET", "http://"+addr+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+token)
				r, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer r.Body.Close()
				b, err := io.ReadAll(r.Body)
				if err != nil || r.StatusCode != 200 || !strings.Contains(string(b), marker) {
					t.Fatalf("%s: status=%d body=%s err=%v", path, r.StatusCode, b, err)
				}
			}
			get("/v1/devices/pump", "upgrade-pump")
			if later {
				get("/v1/devices/pump/registration", "reg-upgrade")
			}
			if populated {
				get("/v1/devices/pump/credentials", "upgrade-identity")
				get("/v1/operations/op_upgrade", "op_upgrade")
				get("/v1/devices/pump/events", "upgrade-event")
				get("/v1/api-keys", "upgrade-key")
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			upgradedDB, err := sql.Open("sqlite", source)
			if err != nil {
				t.Fatal(err)
			}
			upgraded := snapshot(upgradedDB, false)
			if err := upgradedDB.Close(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, upgraded) {
				for i := range before {
					if before[i] != upgraded[i] {
						t.Errorf("migration changed row for %s", queries[i])

					}
				}
				t.Fatal("migration changed a seeded record")
			}
			input, err := os.Open(backup)
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			output, err := os.Create(restored)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = io.Copy(output, input); err != nil {
				t.Fatal(err)
			}
			if err = output.Close(); err != nil {
				t.Fatal(err)
			}
			restoredDB, err := sql.Open("sqlite", restored)
			if err != nil {
				t.Fatal(err)
			}
			defer restoredDB.Close()
			after := snapshot(restoredDB, true)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("restored records differ")
			}
		})
	}
}

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/jackc/pgx/v5"
)

func TestPostgresBackupRestoreDrill(t *testing.T) {
	dsn := os.Getenv("LWM2M_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN not set")
	}
	for _, tool := range []string{"pg_dump", "pg_restore"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not in PATH", tool)
		}
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("connect to test database failed")
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })
	var serverVersion int
	if err := admin.QueryRow(ctx, "SELECT current_setting('server_version_num')::integer").Scan(&serverVersion); err != nil {
		t.Fatal("read PostgreSQL server version failed")
	}
	versionPattern := regexp.MustCompile(`([0-9]+)\.[0-9]+`)
	for _, tool := range []string{"pg_dump", "pg_restore"} {
		out, err := exec.Command(tool, "--version").Output()
		if err != nil {
			t.Fatalf("%s --version failed", tool)
		}
		version := versionPattern.FindStringSubmatch(string(out))
		if len(version) != 2 {
			t.Fatalf("cannot determine %s version", tool)
		}
		major, err := strconv.Atoi(version[1])
		if err != nil {
			t.Fatalf("invalid %s version", tool)
		}
		if major != serverVersion/10000 {
			t.Skipf("%s major version %d does not match server major %d", tool, major, serverVersion/10000)
		}
	}
	dbDSN := func(name string) string {
		if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
			u, err := url.Parse(dsn)
			if err != nil {
				t.Fatal("invalid DSN")
			}
			u.Path = "/" + name
			q := u.Query()
			q.Del("dbname")
			u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20") // pgx reads + literally, as libpq does
			return u.String()
		}
		return dsn + " dbname=" + name
	}
	createDB := func(suffix string) string {
		name := fmt.Sprintf("lwm_drill_%d_%s", time.Now().UnixNano(), suffix)
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
			t.Fatalf("create disposable database: %v", err)
		}
		t.Cleanup(func() {
			if _, err := admin.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
				t.Errorf("drop disposable database: %v", err)
			}
		})
		return dbDSN(name)
	}
	source, target := createDB("source"), createDB("restore")
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	const bootstrap = "lwm_drill_synthetic"
	keyFile := filepath.Join(dir, "keys")
	if err := os.WriteFile(keyFile, []byte(fmt.Sprintf("key_drill sha256:%x admin,devices:read,devices:write,operations:write", sha256.Sum256([]byte(bootstrap)))), 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	client := &http.Client{Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	start := func(database string) *exec.Cmd {
		cmd := exec.Command(binary, "-store=postgres:"+database, "-registration-store=postgres", "-http="+addr, "-api-keys="+keyFile, "-coap=127.0.0.1:0", "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
			res, err := client.Get("http://" + addr + "/readyz")
			if err == nil {
				res.Body.Close()
				if res.StatusCode == 200 {
					return cmd
				}
			}
		}
		t.Fatal("daemon did not become ready; logs withheld to protect DSN")
		return nil
	}
	request := func(token, method, path, body string, status int) string {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status {
			t.Fatalf("%s: status=%d body=%s err=%v", path, res.StatusCode, b, err)
		}
		return string(b)
	}
	cmd := start(source)
	path := "/v1/devices/backup-drill"
	request(bootstrap, "POST", "/v1/devices", `{"endpoint":"backup-drill"}`, 201)
	device := request(bootstrap, "GET", path, "", 200)
	var op operations.Operation
	if err := json.Unmarshal([]byte(request(bootstrap, "POST", path+"/operations", `{"type":"read","paths":["/3/0/0"],"ttlSeconds":3600}`, 202)), &op); err != nil {
		t.Fatal(err)
	}
	if op.ID == "" || op.Status != operations.Queued {
		t.Fatalf("operation not queued: %+v", op)
	}
	opPath := "/v1/operations/" + op.ID
	beforeOp := request(bootstrap, "GET", opPath, "", 200)
	var beforeEvents struct {
		Items []store.Event `json:"items"`
	}
	if err := json.Unmarshal([]byte(request(bootstrap, "GET", path+"/events", "", 200)), &beforeEvents); err != nil {
		t.Fatal(err)
	}
	if len(beforeEvents.Items) == 0 {
		t.Fatal("no events before backup")
	}
	var key struct{ ID, Token string }
	if err := json.Unmarshal([]byte(request(bootstrap, "POST", "/v1/api-keys", `{"scopes":["devices:read"]}`, 201)), &key); err != nil {
		t.Fatal(err)
	}
	if key.ID == "" || key.Token == "" {
		t.Fatal("missing created API key")
	}
	request(key.Token, "GET", path, "", 200)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	dump := filepath.Join(dir, "lwm2m.dump")
	run := func(name string, args ...string) {
		t.Helper()
		if _, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s failed: %v (output withheld to protect DSN)", name, err)
		}
	}
	run("pg_dump", "-Fc", "-f", dump, source)
	run("pg_restore", "--exit-on-error", "-d", target, dump)
	start(target)
	if got := request(bootstrap, "GET", path, "", 200); got != device {
		t.Errorf("device changed: %s", got)
	}
	if got := request(bootstrap, "GET", opPath, "", 200); got != beforeOp {
		t.Errorf("operation changed: %s", got)
	}
	var afterEvents struct {
		Items []store.Event `json:"items"`
	}
	if err := json.Unmarshal([]byte(request(bootstrap, "GET", path+"/events", "", 200)), &afterEvents); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(beforeEvents.Items, afterEvents.Items) {
		t.Error("events changed after restore")
	}
	request(key.Token, "GET", path, "", 200)
}

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestDaemonRecoversKilledJobDispatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs.db")
	// Overlay the runner only in this test's daemon binary. The released daemon
	// has no test hook; the overlay pauses after ClaimTasks has committed.
	runner, err := filepath.Abs("../../apiv1/jobs_runner.go")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(runner)
	if err != nil {
		t.Fatal(err)
	}
	const anchor = "				var admissionErr error"
	if strings.Count(string(source), anchor) != 1 {
		t.Fatal("job runner claim hook anchor changed")
	}
	instrumented := strings.Replace(string(source), "\"bytes\"", "\"bytes\"\n	\"os\"", 1)
	instrumented = strings.Replace(instrumented, anchor, `				if marker := os.Getenv("LWM2M_TEST_CLAIM_MARKER"); marker != "" && len(claimed) > 0 {
					if err := os.WriteFile(marker, []byte("claimed"), 0600); err != nil { panic(err) }
					select {}
				}
`+anchor, 1)
	overlaySource := filepath.Join(dir, "jobs_runner.go")
	if err := os.WriteFile(overlaySource, []byte(instrumented), 0600); err != nil {
		t.Fatal(err)
	}
	claimFile, err := filepath.Abs("../../store/sqlite/jobs_claim.go")
	if err != nil {
		t.Fatal(err)
	}
	claimSource, err := os.ReadFile(claimFile)
	if err != nil {
		t.Fatal(err)
	}
	const leaseAnchor = "const jobClaimTTL = 5 * time.Minute"
	if strings.Count(string(claimSource), leaseAnchor) != 1 {
		t.Fatal("lease TTL anchor changed")
	}
	claimOverlay := filepath.Join(dir, "jobs_claim.go")
	if err := os.WriteFile(claimOverlay, []byte(strings.Replace(string(claimSource), leaseAnchor, "const jobClaimTTL = 2 * time.Second", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(struct{ Replace map[string]string }{map[string]string{runner: overlaySource, claimFile: claimOverlay}})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-overlay", overlayPath, "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const count = 1
	devices := make([]string, count)
	for i := range devices {
		devices[i] = fmt.Sprintf("device-%03d", i)
	}
	job := apiv1.Job{ID: "orphan-job", Target: apiv1.JobTarget{Devices: devices}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/1"],"ttlSeconds":1}`)}, Rollout: apiv1.JobRollout{MaxConcurrent: count, FailureThresholdPercent: 100}, TTLSeconds: 60}
	if err := db.Jobs().Create("default", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.Jobs().StartJob("default", job.ID, devices, time.Now()); !ok || err != nil {
		t.Fatalf("start job: %v %v", ok, err)
	}
	audit, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := audit.Exec(`CREATE TABLE task_history(payload BLOB NOT NULL); CREATE TRIGGER record_task_update AFTER UPDATE ON job_tasks BEGIN INSERT INTO task_history(payload) VALUES(new.payload); END`); err != nil {
		t.Fatal(err)
	}
	if err := audit.Close(); err != nil {
		t.Fatal(err)
	}
	// Keep the initialized connection open across both daemon runs. Opening a
	// second store while the daemon writes can race SQLite migrations.
	defer db.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	coapAddr := udp.LocalAddr().String()
	_ = udp.Close()
	marker := filepath.Join(dir, "claimed")
	start := func(pause bool) *exec.Cmd {
		t.Helper()
		interval := "10m"
		if pause {
			interval = "50ms"
		}
		cmd := exec.Command(binary, "-job-tick-interval="+interval, "-job-claim-recovery-interval=500ms", "-store", "sqlite:"+path, "-http", addr, "-coap", coapAddr, "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
		for _, env := range os.Environ() {
			if !strings.HasPrefix(env, "LWM2M_TEST_CLAIM_MARKER=") {
				cmd.Env = append(cmd.Env, env)
			}
		}
		if pause {
			cmd.Env = append(cmd.Env, "LWM2M_TEST_CLAIM_MARKER="+marker)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		client := &http.Client{Timeout: time.Second}
		defer client.CloseIdleConnections()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			res, err := client.Get("http://" + addr + "/readyz")
			if err == nil {
				res.Body.Close()
				if res.StatusCode == http.StatusOK {
					return cmd
				}
			}
		}
		t.Fatal("daemon did not become ready")
		return nil
	}
	cmd := start(true)
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not signal a persisted claim")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(db.Jobs().ListTasks("default", job.ID, "dispatching")) == 0 {
		t.Fatal("signaled claim was not persisted")
	}
	// The raw lease reader has no busy timeout. Stop and reap the daemon
	// before opening it, so it cannot collide with the daemon's writes.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	leaseDB, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var expires int64
	if err := leaseDB.QueryRow(`SELECT expires_at FROM job_claim_leases WHERE tenant=? AND job_id=?`, "default", job.ID).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	if err := leaseDB.Close(); err != nil {
		t.Fatal(err)
	}
	claims := len(db.Jobs().ListTasks("default", job.ID, "dispatching"))
	if claims == 0 {
		t.Fatal("process was not killed mid-dispatch")
	}
	restarted := start(false)
	client := testclient.New(testclient.Config{Endpoint: devices[0]})
	defer client.Close()
	client.AddObject(3)
	client.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Code == codes.GET && r.Path == "/3/0/1" {
			cf := lwm2m.FormatText
			return codes.Content, &cf, []byte("prompt"), true
		}
		return 0, nil, nil, false
	})
	if err := client.Dial(coapAddr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if res, err := client.Register(ctx); err != nil || res.Code != codes.Created {
		t.Fatalf("register: %+v %v", res, err)
	}
	// The test-only overlay shortens the lease; its real expiry is not modified.
	// A ten-minute runner tick must not delay recovery-driven redispatch.
	deadline = time.Unix(0, expires).Add(500 * time.Millisecond)
	var tasks []apiv1.JobTask
	for time.Now().Before(deadline) {
		tasks = db.Jobs().ListTasks("default", job.ID, "")
		if len(tasks) == 1 && tasks[0].Status == "succeeded" && tasks[0].Operation != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(tasks) != 1 || tasks[0].Status != "succeeded" || tasks[0].Operation == "" {
		t.Fatalf("task not completed within lease + sweep interval: %+v", tasks)
	}
	// Observe two more sweeps to catch a second delivery or terminal update.
	time.Sleep(time.Second + 100*time.Millisecond)
	reads := 0
	for _, req := range client.Requests() {
		if req.Code == codes.GET && req.Path == "/3/0/1" {
			reads++
		}
	}
	if reads != 1 {
		t.Fatalf("got %d device requests, want exactly one", reads)
	}
	// Stop the owned daemon before inspecting the database with a raw connection.
	// Unlike sqlite.Open, that connection has no busy timeout for concurrent writes.
	if err := restarted.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = restarted.Wait()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	rows, err := raw.Query(`SELECT payload FROM task_history`)
	if err != nil {
		t.Fatal(err)
	}
	terminal := 0
	for rows.Next() {
		var data []byte
		var task apiv1.JobTask
		if err := rows.Scan(&data); err != nil {
			t.Fatal(err)
		}
		if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&task); err != nil {
			t.Fatal(err)
		}
		if task.Status == "succeeded" {
			terminal++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if terminal != 1 {
		t.Fatalf("got %d successful terminal task updates, want exactly one", terminal)
	}
	var duplicate int
	if err := raw.QueryRow(`SELECT count(*) FROM (SELECT device FROM operations WHERE tenant='default' GROUP BY device HAVING count(*) > 1)`).Scan(&duplicate); err != nil {
		t.Fatal(err)
	}
	if duplicate != 0 {
		t.Fatalf("%d devices got duplicate operations", duplicate)
	}
}

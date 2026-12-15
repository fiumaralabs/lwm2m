package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptFixtureAbsentFromPlainBuild(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	out, err := exec.Command("go", "tool", "nm", binary).CombinedOutput()
	if err != nil {
		t.Fatalf("nm: %v: %s", err, out)
	}
	if bytes.Contains(out, []byte("runReceiptFixture")) || bytes.Contains(out, []byte("fixtureRegistrations")) {
		t.Fatal("fixture symbols present in plain build")
	}
	help, _ := exec.Command(binary, "-h").CombinedOutput()
	if bytes.Contains(bytes.ToLower(help), []byte("-fixture")) {
		t.Fatal("fixture flag present in plain build")
	}
}

func TestReceiptUpgradeFixtureProcess(t *testing.T) {
	if _, err := os.Stat("receipt_fixture.go"); os.IsNotExist(err) {
		t.Fatal("receipt fixture is not implemented")
	}
	dir := t.TempDir()
	fixture, client := filepath.Join(dir, "fixture"), filepath.Join(dir, "client")
	for _, b := range []struct{ out, pkg, tag string }{{fixture, ".", "fixture"}, {client, "../lwm2m-client", ""}} {
		args := []string{"build", "-o", b.out}
		if b.tag != "" {
			args = append(args, "-tags", b.tag)
		}
		args = append(args, b.pkg)
		if out, err := exec.Command("go", args...).CombinedOutput(); err != nil {
			t.Fatalf("build: %v: %s", err, out)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, fixture)
	accepted := time.Now().UTC().AddDate(0, -1, 0).Truncate(time.Second)
	cmd.Env = append(os.Environ(), "LWM2M_RECEIPT_FIXTURE=1", "LWM2M_FIXTURE_TIME="+accepted.Format(time.RFC3339Nano))
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	scan := bufio.NewScanner(out)
	type message struct{ Event, Coaps, HTTP, ID string }
	read := func(want string) message {
		t.Helper()
		if !scan.Scan() {
			t.Fatalf("fixture closed: %v", scan.Err())
		}
		var m message
		if err := json.Unmarshal(scan.Bytes(), &m); err != nil || m.Event != want {
			t.Fatalf("fixture message %q: %v", scan.Text(), err)
		}
		return m
	}
	ready := read("ready")
	c := exec.Command(client, "-server", "coaps://"+ready.Coaps, "-ep", "fixture", "-psk", "30313233343536373839616263646566", "-send", "100ms")
	c.Stderr = os.Stderr
	c.Stdout = os.Stderr
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	seeded := read("seeded")
	type page struct {
		Items []struct {
			ID, Kind   string
			Endpoint   *string
			AcceptedAt time.Time `json:"accepted_at"`
		}
		Next string `json:"nextCursor"`
	}
	get := func(path string) page {
		t.Helper()
		req, _ := http.NewRequest("GET", "http://"+ready.HTTP+path, nil)
		req.Header.Set("Authorization", "Bearer lwm_test_fixture")
		hc := http.Client{Timeout: 3 * time.Second}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var p page
		if resp.StatusCode != 200 {
			t.Fatalf("feed status %s", resp.Status)
		}
		if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := get("/v1/uplink-receipts")
	if len(first.Items) != 1 || first.Items[0].ID == "" || first.Items[0].ID != seeded.ID || first.Items[0].Kind != "existing_admission" || first.Items[0].Endpoint == nil || *first.Items[0].Endpoint != "fixture" || first.Next == "" {
		t.Fatalf("first page %+v seeded %+v", first, seeded)
	}
	if !first.Items[0].AcceptedAt.Equal(accepted.Add(-time.Second)) {
		t.Fatalf("unexpected first acceptance: %s", first.Items[0].AcceptedAt)
	}
	fmt.Fprintln(in, "release")
	done := read("completed")
	if done.ID != seeded.ID {
		t.Fatalf("receipt id changed: %+v %+v", seeded, done)
	}
	nextPath := "/v1/uplink-receipts?cursor=" + url.QueryEscape(first.Next)
	var next page
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		next = get(nextPath)
		if len(next.Items) > 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(next.Items) <= 1 {
		t.Fatalf("periodic sender did not produce an additional receipt: %+v", next)
	}
	matches := 0
	for _, item := range next.Items {
		if item.ID != seeded.ID {
			continue
		}
		matches++
		if item.Kind != "effect_completed" || !item.AcceptedAt.Equal(first.Items[0].AcceptedAt) || item.Endpoint == nil || *item.Endpoint != "fixture" {
			t.Fatalf("upgraded receipt %+v", item)
		}
	}
	if matches != 1 {
		t.Fatalf("expected one upgraded receipt for %s, got %d: %+v", seeded.ID, matches, next)
	}
}

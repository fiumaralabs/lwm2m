package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPostgresStoreConfiguration(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	for _, tc := range []struct {
		name    string
		args    []string
		message string
	}{
		{"invalid", []string{"-store=invalid"}, "invalid -store: expected memory, sqlite:<path> or postgres:<dsn>"},
		{"registration", []string{"-store=postgres:postgres://user:secret@127.0.0.1:1/db", "-registration-store=sqlite"}, "-registration-store=sqlite requires -store=sqlite:<path>"},
		{"registration-postgres-memory", []string{"-store=memory", "-registration-store=postgres"}, "-registration-store=postgres requires -store=postgres:<dsn>"},
		{"registration-postgres-sqlite", []string{"-store=sqlite:" + filepath.Join(t.TempDir(), "secret"), "-registration-store=postgres"}, "-registration-store=postgres requires -store=postgres:<dsn>"},
		{"connection", []string{"-store=postgres:postgres://user:secret@127.0.0.1:1/db"}, "cannot open PostgreSQL store"},
		{"admission", []string{"-store=postgres:postgres://user:secret@127.0.0.1:1/db", "-admission-url=https://example.com/v1/admission-decisions", "-admission-request-key-ref=REQUEST", "-admission-response-key-ref=RESPONSE"}, "cannot open PostgreSQL admission store"},
		{"max-conns", []string{"-postgres-max-conns=1"}, "postgres-max-conns must be at least 2"},
		{"call-timeout", []string{"-postgres-call-timeout=0"}, "postgres-call-timeout must be at least 1s"},
		{"backup", []string{"backup", "-store=postgres:postgres://user:secret@127.0.0.1:1/db", "-out=unused"}, "backup -store requires a SQLite database path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := exec.Command(binary, tc.args...).CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.message) {
				t.Fatalf("unexpected result %v: %s", err, out)
			}
			if strings.Contains(string(out), "secret") {
				t.Fatal("password leaked in output")
			}
		})
	}
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, []byte(`{"store":"postgres:postgres://user:secret@127.0.0.1:1/db"}`), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(binary, "-config="+config).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "cannot open PostgreSQL store") || strings.Contains(string(out), "secret") {
		t.Fatal("config store did not fail safely")
	}
}

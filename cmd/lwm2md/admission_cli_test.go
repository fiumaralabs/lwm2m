package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdmissionFlagsAndFileFailFast(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	postgres := []string{"-store=postgres:postgres://127.0.0.1:1/db", "-admission-url=https://example.com/v1/admission-decisions", "-admission-request-key-ref=REQUEST", "-admission-response-key-ref=RESPONSE"}
	tests := []struct {
		name   string
		args   []string
		config string
		want   string
	}{
		{"flags", []string{"-admission-url=https://example.com/v1/admission-decisions"}, "", "admission requires -store=sqlite"},
		{"config", nil, `{"admission-url":"https://example.com/v1/admission-decisions"}`, "admission requires -store=sqlite"},
		{"max conns flag", append(postgres[:len(postgres):len(postgres)], "-admission-postgres-max-conns=0"), "", "admission-postgres-max-conns must be at least 1"},
		{"max conns config", postgres, `{"admission-postgres-max-conns":-1}`, "admission-postgres-max-conns must be at least 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := tt.args
			if tt.config != "" {
				p := filepath.Join(t.TempDir(), "settings.json")
				if err := os.WriteFile(p, []byte(tt.config), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "-config", p)
			}
			out, err := exec.Command(binary, args...).CombinedOutput()
			if err == nil || !strings.Contains(string(out), tt.want) {
				t.Fatalf("got %v: %s; want %s", err, out, tt.want)
			}
		})
	}
}

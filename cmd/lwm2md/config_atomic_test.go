package main

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConfigInvalidDurationLeavesDefaults(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	coap := fs.String("coap", ":5683", "")
	interval := fs.Duration("job-tick-interval", time.Second, "")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"coap":"changed","job-tick-interval":"not-a-duration"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := applyConfig(fs, path); err == nil {
		t.Fatal("expected invalid duration error")
	}
	if *coap != ":5683" || *interval != time.Second {
		t.Fatalf("rejected config changed flags: coap=%q interval=%s", *coap, *interval)
	}
}

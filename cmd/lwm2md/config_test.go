package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestInvalidBlockSizeAtStartup(t *testing.T) {
	for _, size := range []string{"0", "100", "2048"} {
		t.Run(size, func(t *testing.T) {
			cmd := exec.Command("go", "run", ".", "-block-size="+size)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "block-size must be a power of two between 16 and 1024") {
				t.Fatalf("expected block size validation error, got %v: %s", err, out)
			}
		})
	}
}

func TestInvalidEventLogCapsAtStartup(t *testing.T) {
	for _, arg := range []string{"-event-log-max-events=0", "-event-log-max-bytes=-1"} {
		out, err := exec.Command("go", "run", ".", arg).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "event-log-max-events and event-log-max-bytes must be positive") {
			t.Fatalf("%s: expected validation error, got %v: %s", arg, err, out)
		}
	}
}

func TestConfigUnknownKeyAtStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"not-a-flag": 1}`), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "run", ".", "-config", path)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "not-a-flag") {
		t.Fatalf("expected unknown key error, got %v: %s", err, out)
	}
}

func TestConfigPrecedence(t *testing.T) {
	tests := []struct {
		name, contents string
		args           []string
		want           map[string]string
		err            string
	}{
		{name: "defaults", want: map[string]string{"coap": ":5683", "metrics": "true", "cid": "6"}},
		{name: "block size file", contents: `{"block-size":256}`, want: map[string]string{"block-size": "256"}},
		{name: "block size flag overrides file", contents: `{"block-size":256}`, args: []string{"-block-size=512"}, want: map[string]string{"block-size": "512"}},
		{name: "event log caps", contents: `{"event-log-max-events":5,"event-log-max-bytes":1000}`, args: []string{"-event-log-max-bytes=2000"}, want: map[string]string{"event-log-max-events": "5", "event-log-max-bytes": "2000"}},
		{name: "pending handshakes", contents: `{"max-pending-handshakes":100}`, want: map[string]string{"max-pending-handshakes": "100"}},
		{name: "unregistered peers", contents: `{"max-unregistered-peers":100}`, want: map[string]string{"max-unregistered-peers": "100"}},
		{name: "concurrent admissions", contents: `{"max-concurrent-admissions":10}`, want: map[string]string{"max-concurrent-admissions": "10"}},
		{name: "UDP transport", contents: `{"udp-transport":"lean"}`, want: map[string]string{"udp-transport": "lean"}},
		{name: "postgres connections", contents: `{"postgres-max-conns":30}`, want: map[string]string{"postgres-max-conns": "30"}},
		{name: "postgres call timeout", contents: `{"postgres-call-timeout":"3s"}`, want: map[string]string{"postgres-call-timeout": "3s"}},
		{name: "invalid postgres call timeout", contents: `{"postgres-call-timeout":"soon"}`, err: "postgres-call-timeout"},
		{name: "job interval file", contents: `{"job-tick-interval":"25ms"}`, want: map[string]string{"job-tick-interval": "25ms"}},
		{name: "job interval flag overrides file", contents: `{"job-tick-interval":"25ms"}`, args: []string{"-job-tick-interval=50ms"}, want: map[string]string{"job-tick-interval": "50ms"}},
		{name: "server key path", contents: `{"server-certificate":"cert.pem","server-key":"key.pem"}`, want: map[string]string{"server-certificate": "cert.pem", "server-key": "key.pem"}},
		{name: "file only", contents: `{"coap":"","coaps":"a","tcp":"b","http":"c","metrics":false,"timeseries":false,"store":"sqlite:x","prefix":"/x","api-keys":"k","bs-coap":"d","bs-coaps":"e","bs-http":"f","cid":0,"fw-dir":"g","fw-coap":"h","fw-coaps":"i","v":true}`, want: map[string]string{"coap": "", "coaps": "a", "tcp": "b", "http": "c", "metrics": "false", "timeseries": "false", "store": "sqlite:x", "prefix": "/x", "api-keys": "k", "bs-coap": "d", "bs-coaps": "e", "bs-http": "f", "cid": "0", "fw-dir": "g", "fw-coap": "h", "fw-coaps": "i", "v": "true"}},
		{name: "explicit flags override including defaults", contents: `{"coap":"file","metrics":false,"cid":0,"prefix":"/file"}`, args: []string{"-coap=:5683", "-metrics=true", "-cid=6"}, want: map[string]string{"coap": ":5683", "metrics": "true", "cid": "6", "prefix": "/file"}},
		{name: "unknown key", contents: `{"bad-key":true}`, err: "bad-key"},
		{name: "wrong type", contents: `{"cid":"six"}`, err: "cid"},
		{name: "null is not a flag value", contents: `{"metrics":null}`, err: "metrics"},
		{name: "null is not an object", contents: `null`, err: "object"},
		{name: "missing file", contents: "missing", err: "no such file"},
		{name: "trailing data", contents: `{} {}`, err: "multiple JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			defaults := map[string]string{"server-certificate": "", "server-key": "", "coap": ":5683", "coaps": ":5684", "tcp": "", "http": ":8080", "store": "memory", "prefix": "/api", "api-keys": "", "bs-coap": ":5783", "bs-coaps": ":5784", "bs-http": ":8081", "fw-dir": "", "fw-coap": ":5693", "fw-coaps": ":5694"}
			for name, value := range defaults {
				fs.String(name, value, "")
			}
			fs.Bool("metrics", true, "")
			fs.Bool("timeseries", true, "")
			fs.Bool("v", false, "")
			fs.Duration("job-tick-interval", time.Second, "")
			fs.Int("cid", 6, "")
			fs.Int("block-size", 512, "")
			fs.Int("max-pending-handshakes", 8192, "")
			fs.Int("max-unregistered-peers", 100000, "")
			fs.Int("max-concurrent-admissions", 64, "")
			fs.String("udp-transport", "gocoap", "")
			fs.Int("postgres-max-conns", 20, "")
			fs.Duration("postgres-call-timeout", 10*time.Second, "")
			fs.Int("event-log-max-events", 100000, "")
			fs.Int("event-log-max-bytes", 64<<20, "")
			if err := fs.Parse(tt.args); err != nil {
				t.Fatal(err)
			}
			var err error
			if tt.contents != "" {
				path := filepath.Join(t.TempDir(), "config.json")
				if tt.contents != "missing" {
					if err := os.WriteFile(path, []byte(tt.contents), 0600); err != nil {
						t.Fatal(err)
					}
				}
				err = applyConfig(fs, path)
			}
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("error = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := make(map[string]string)
			for name := range tt.want {
				got[name] = fs.Lookup(name).Value.String()
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

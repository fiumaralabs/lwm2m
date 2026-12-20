package main

import (
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// fuzzConfigFlags mirrors the config fields while preserving their flag types.
func fuzzConfigFlags() *flag.FlagSet {
	fs := flag.NewFlagSet("fuzz", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	typ := reflect.TypeOf(fileConfig{})
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		name := field.Tag.Get("json")
		switch {
		case name == "job-tick-interval" || name == "admission-timeout":
			fs.Duration(name, time.Second, "")
		case field.Type.Elem().Kind() == reflect.String:
			fs.String(name, "default", "")
		case field.Type.Elem().Kind() == reflect.Bool:
			fs.Bool(name, true, "")
		case field.Type.Elem().Kind() == reflect.Int:
			fs.Int(name, 6, "")
		default:
			panic("unsupported config field type")
		}
	}
	return fs
}

func FuzzApplyConfig(f *testing.F) {
	for _, seed := range []string{
		`{}`, `{"coap":"file","metrics":false,"cid":0}`,
		`{"job-tick-interval":"25ms"}`, `{"admission-timeout":"bad"}`,
		`{"bad-key":true}`, `{"cid":"six"}`, `{"metrics":null}`, `null`, `{} {}`,
	} {
		f.Add([]byte(seed))
	}
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(dir, "config.json")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		fs := fuzzConfigFlags()
		err := applyConfig(fs, path)
		if err != nil {
			fs.VisitAll(func(flag *flag.Flag) {
				if flag.Value.String() != flag.DefValue {
					t.Errorf("rejected config changed %s: got %q, default %q", flag.Name, flag.Value.String(), flag.DefValue)
				}
			})
		}
		if !json.Valid(data) && err == nil {
			t.Fatal("malformed JSON accepted")
		}
		// An unknown field must be rejected even when another field is valid.
		if err := os.WriteFile(path, append([]byte(`{"unknown-fuzz-field":`), append(data, '}')...), 0600); err != nil {
			t.Fatal(err)
		}
		if err := applyConfig(fuzzConfigFlags(), path); err == nil {
			t.Fatal("unknown field accepted")
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		explicit := fuzzConfigFlags()
		explicit.VisitAll(func(flag *flag.Flag) {
			if err := explicit.Set(flag.Name, flag.DefValue); err != nil {
				t.Fatal(err)
			}
		})
		_ = applyConfig(explicit, path)
		explicit.VisitAll(func(flag *flag.Flag) {
			if got := flag.Value.String(); got != flag.DefValue {
				t.Errorf("explicit flag %s overridden: got %q, want %q", flag.Name, got, flag.DefValue)
			}
		})
	})
}

func FuzzAdmissionConfig(f *testing.F) {
	f.Add("https://example.com/v1/admission-decisions", "5s", "REQUEST", "RESPONSE")
	f.Add("http://example.com/", "-1s", "", "")
	f.Add("", "0s", "", "")
	f.Fuzz(func(t *testing.T, endpoint, timeout, request, response string) {
		d, err := time.ParseDuration(timeout)
		if err != nil {
			return
		}
		hook, err := buildAdmissionHook(admissionSettings{URL: endpoint, Timeout: d, RequestKeyRef: request, ResponseKeyRef: response}, "sqlite::memory:")
		if err == nil && hook != nil {
			if err := hook.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func FuzzJWTConfig(f *testing.F) {
	for _, seed := range []string{`{"reader":["devices:read"]}`, `[]`, `null`, `{"reader":["invalid"]}`, `{}`, `{"reader":`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, scopes string) {
		_, err := configureJWT("issuer", "aud", "https://example.org/jwks", "", "tenant", "roles", scopes)
		if scopes != "" && !json.Valid([]byte(scopes)) && err == nil {
			t.Fatal("malformed role scopes accepted")
		}
	})
}

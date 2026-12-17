package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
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
)

func TestDaemonJWTConfiguration(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	jwks, _ := json.Marshal(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "one", "alg": "RS256", "use": "sig", "n": enc(key.N.Bytes()), "e": "AQAB"}}})
	jwksPath := filepath.Join(dir, "jwks.json")
	if err := os.WriteFile(jwksPath, jwks, 0600); err != nil {
		t.Fatal(err)
	}
	rawKey := "lwm_example_testcredential"
	hash := sha256.Sum256([]byte(rawKey))
	keyPath := filepath.Join(dir, "keys")
	if err := os.WriteFile(keyPath, []byte(fmt.Sprintf("key_example sha256:%x devices:read\n", hash)), 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	cfg := map[string]string{"http": addr, "coap": "", "coaps": "", "bs-coap": "", "bs-coaps": "", "bs-http": "", "api-keys": keyPath, "jwt-issuer": "issuer", "jwt-audience": "audience", "jwt-jwks-file": jwksPath, "jwt-tenant-claim": "tenant", "jwt-roles-claim": "roles", "jwt-role-scopes": `{"reader":["devices:read"]}`}
	data, _ := json.Marshal(cfg)
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg["jwt-issuer"] = "wrong"
	data, _ = json.Marshal(cfg)
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-config", configPath, "-jwt-issuer=issuer")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	client := &http.Client{Timeout: time.Second}
	url := "http://" + addr + "/v1/devices"
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, err := client.Get(url)
		if err == nil {
			r.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not start: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	token := func(exp time.Time, bad bool) string {
		header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "one"})
		payload, _ := json.Marshal(map[string]any{"iss": "issuer", "aud": "audience", "exp": exp.Unix(), "tenant": "default", "roles": []string{"reader"}})
		input := enc(header) + "." + enc(payload)
		sum := sha256.Sum256([]byte(input))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		if bad {
			sig[0] ^= 1
		}
		return input + "." + enc(sig)
	}
	for _, tc := range []struct {
		name, credential string
		want             int
	}{{"valid", token(time.Now().Add(time.Hour), false), 200}, {"signature", token(time.Now().Add(time.Hour), true), 401}, {"expired", token(time.Now().Add(-time.Hour), false), 401}, {"api key", rawKey, 200}} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest("GET", url, nil)
			req.Header.Set("Authorization", "Bearer "+tc.credential)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
	invalid := exec.Command(binary, "-jwt-issuer=issuer")
	out, err := invalid.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "JWT") {
		t.Fatalf("invalid JWT configuration did not fail clearly: %v %s", err, out)
	}
}

func TestConfigureJWTInvalid(t *testing.T) {
	for _, tc := range []struct{ name, issuer, audience, url, file, tenant, roles, scopes string }{
		{name: "incomplete", issuer: "issuer"},
		{name: "both sources", issuer: "issuer", audience: "aud", url: "https://example.org/jwks", file: "missing", tenant: "tenant", roles: "roles"},
		{name: "bad URL", issuer: "issuer", audience: "aud", url: "://bad", tenant: "tenant", roles: "roles"},
		{name: "missing file", issuer: "issuer", audience: "aud", file: "missing", tenant: "tenant", roles: "roles"},
		{name: "bad roles", issuer: "issuer", audience: "aud", url: "https://example.org/jwks", tenant: "tenant", roles: "roles", scopes: "[]"},
		{name: "bad scope", issuer: "issuer", audience: "aud", url: "https://example.org/jwks", tenant: "tenant", roles: "roles", scopes: `{"reader":["invalid"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := configureJWT(tc.issuer, tc.audience, tc.url, tc.file, tc.tenant, tc.roles, tc.scopes); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	if v, err := configureJWT("", "", "", "", "", "", ""); err != nil || v != nil {
		t.Fatalf("unset config: %v, %v", v, err)
	}
}

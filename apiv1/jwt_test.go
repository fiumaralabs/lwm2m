package apiv1

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"

	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestJWTAuthentication(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "one", "alg": "RS256", "use": "sig", "n": enc(key.N.Bytes()), "e": "AQAB"}}})
	}))
	defer server.Close()
	v, err := NewJWTValidator(JWTConfig{Issuer: "issuer", Audience: "audience", JWKSURL: server.URL, TenantClaim: "tenant", RolesClaim: "roles", RoleScopes: map[string][]string{"reader": {"devices:read"}}})
	if err != nil {
		t.Fatal(err)
	}
	handler := authenticate(Keys{}, v, RequireScope("devices:read")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if TenantFrom(r.Context()) != "tenant-a" {
			t.Error("incorrect tenant")
		}
		w.WriteHeader(204)
	})))
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
		kid    string
		alg    string
		bad    bool
		want   int
	}{
		{name: "valid", want: 204}, {name: "issuer", mutate: func(c map[string]any) { c["iss"] = "wrong" }, want: 401},
		{name: "audience", mutate: func(c map[string]any) { c["aud"] = "wrong" }, want: 401},
		{name: "expired", mutate: func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, want: 401},
		{name: "not yet valid", mutate: func(c map[string]any) { c["nbf"] = time.Now().Add(time.Hour).Unix() }, want: 401},
		{name: "signature", bad: true, want: 401}, {name: "none", alg: "none", want: 401}, {name: "unknown key", kid: "unknown", want: 401},
		{name: "hmac", alg: "HS256", want: 401},
		{name: "missing expiry", mutate: func(c map[string]any) { delete(c, "exp") }, want: 401},
		{name: "missing tenant", mutate: func(c map[string]any) { delete(c, "tenant") }, want: 401},
		{name: "missing roles", mutate: func(c map[string]any) { delete(c, "roles") }, want: 403},
		{name: "unmapped role", mutate: func(c map[string]any) { c["roles"] = []string{"other"} }, want: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := map[string]any{"iss": "issuer", "aud": "audience", "exp": time.Now().Add(time.Hour).Unix(), "tenant": "tenant-a", "roles": []string{"reader"}}
			if tc.mutate != nil {
				tc.mutate(claims)
			}
			kid := tc.kid
			if kid == "" {
				kid = "one"
			}
			alg := tc.alg
			if alg == "" {
				alg = "RS256"
			}
			header, _ := json.Marshal(map[string]string{"alg": alg, "kid": kid})
			payload, _ := json.Marshal(claims)
			input := enc(header) + "." + enc(payload)
			hash := sha256.Sum256([]byte(input))
			sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
			if err != nil {
				t.Fatal(err)
			}
			if tc.bad {
				sig[0] ^= 1
			}
			token := input + "." + enc(sig)
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("got %d want %d: %s", rec.Code, tc.want, strings.TrimSpace(rec.Body.String()))
			}
		})
	}
}

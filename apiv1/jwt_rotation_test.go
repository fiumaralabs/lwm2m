package apiv1

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func TestJWTRotationAndES256(t *testing.T) {
	key1, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	key2, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var requests atomic.Int32
	var rotate atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		key := key1
		id := "one"
		if rotate.Load() {
			key = key2
			id = "two"
		}
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: id, Algorithm: "ES256", Use: "sig"}}})
	}))
	defer srv.Close()
	v, err := NewJWTValidator(JWTConfig{Issuer: "iss", Audience: "aud", JWKSURL: srv.URL, TenantClaim: "tenant", RolesClaim: "roles", RoleScopes: map[string][]string{"reader": {"devices:read"}}})
	if err != nil {
		t.Fatal(err)
	}
	sign := func(key *ecdsa.PrivateKey, id string) string {
		signer, e := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", id))
		if e != nil {
			t.Fatal(e)
		}
		token, e := jwt.Signed(signer).Claims(map[string]any{"iss": "iss", "aud": "aud", "exp": time.Now().Add(time.Hour).Unix(), "tenant": "one", "roles": []string{"reader"}}).Serialize()
		if e != nil {
			t.Fatal(e)
		}
		return token
	}
	ctx := t.Context()
	first := sign(key1, "one")
	next := sign(key2, "two")
	if _, err = v.validate(ctx, first); err != nil {
		t.Fatal(err)
	}
	rotate.Store(true)
	if _, err = v.validate(ctx, next); err != nil {
		t.Fatalf("rotated key rejected: %v", err)
	}
	for i := 0; i < 20; i++ {
		_, _ = v.validate(ctx, sign(key1, "random"))
	}
	if n := requests.Load(); n != 2 {
		t.Fatalf("fetches = %d, want 2", n)
	}
}

func TestJWTStaticJWKSRouter(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "one"}}})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewJWTValidator(JWTConfig{Issuer: "iss", Audience: "aud", StaticJWKS: data, TenantClaim: "tenant", RolesClaim: "roles", RoleScopes: map[string][]string{"reader": {"devices:read"}}})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "one"))
	if err != nil {
		t.Fatal(err)
	}
	token, err := jwt.Signed(signer).Claims(map[string]any{"iss": "iss", "aud": "aud", "exp": time.Now().Add(time.Hour).Unix(), "tenant": "default", "roles": []string{"reader"}}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		validator *JWTValidator
		want      int
	}{{nil, 401}, {v, 200}} {
		req := httptest.NewRequest(http.MethodGet, "/v1/devices", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		New(Options{JWT: tc.validator}).ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("status %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
		}
	}
}

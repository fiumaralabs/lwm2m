package apiv1

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// JWTConfig configures a trusted issuer and its authorization claim mapping.
// StaticJWKS is a JSON-encoded public JWKS; configure it or JWKSURL, not both.
type JWTConfig struct {
	Issuer, Audience, JWKSURL, TenantClaim, RolesClaim string
	StaticJWKS                                         []byte
	RoleScopes                                         map[string][]string
	ClockSkew                                          time.Duration
}

// JWTValidator caches public verification keys and is safe for concurrent use.
type JWTValidator struct {
	config             JWTConfig
	mu                 sync.Mutex
	keys               jose.JSONWebKeySet
	fetched, attempted time.Time
	client             *http.Client
}

// NewJWTValidator validates configuration without fetching remote keys.
func NewJWTValidator(c JWTConfig) (*JWTValidator, error) {
	if c.Issuer == "" || c.Audience == "" || c.TenantClaim == "" || c.RolesClaim == "" || c.ClockSkew < 0 || (c.JWKSURL == "") == (len(c.StaticJWKS) == 0) {
		return nil, errors.New("invalid JWT configuration")
	}
	if c.JWKSURL != "" {
		u, err := url.Parse(c.JWKSURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return nil, errors.New("invalid JWKS URL")
		}
	}
	copyRoles := make(map[string][]string, len(c.RoleScopes))
	for role, values := range c.RoleScopes {
		for _, scope := range values {
			if scope == "" || !strings.Contains(scopes, ","+scope+",") {
				return nil, errors.New("invalid JWT scope")
			}
		}
		copyRoles[role] = append([]string(nil), values...)
	}
	c.RoleScopes = copyRoles
	v := &JWTValidator{config: c, client: &http.Client{Timeout: 5 * time.Second}}
	if len(c.StaticJWKS) > 0 {
		if err := json.Unmarshal(c.StaticJWKS, &v.keys); err != nil || len(v.keys.Keys) == 0 {
			return nil, errors.New("invalid static JWKS")
		}
		v.config.StaticJWKS = nil
	}
	return v, nil
}

func (v *JWTValidator) key(ctx context.Context, kid, alg string) (any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	find := func() any {
		for _, k := range v.keys.Keys {
			if k.KeyID != kid || !k.Valid() || !k.IsPublic() || (k.Use != "" && k.Use != "sig") || (k.Algorithm != "" && k.Algorithm != alg) {
				continue
			}
			switch p := k.Key.(type) {
			case *rsa.PublicKey:
				if alg == "RS256" && p.N.BitLen() >= 2048 {
					return p
				}
			case *ecdsa.PublicKey:
				if alg == "ES256" && p.Curve == elliptic.P256() {
					return p
				}
			}
		}
		return nil
	}
	k := find()
	// An initial successful fetch permits one immediate unknown-key refresh.
	// Thereafter fetch attempts, including failures, are limited to one per minute.
	if v.config.JWKSURL != "" && (k == nil || now.Sub(v.fetched) >= time.Hour) && (v.attempted.IsZero() || now.Sub(v.attempted) >= time.Minute) {
		initial := v.fetched.IsZero()
		v.attempted = now
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.config.JWKSURL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := v.client.Do(req)
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				data, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
				var set jose.JSONWebKeySet
				if e == nil && len(data) <= 1<<20 && json.Unmarshal(data, &set) == nil && len(set.Keys) > 0 {
					v.keys = set
					v.fetched = now
					if initial && find() != nil {
						v.attempted = time.Time{}
					}
				}
			}
		}
		k = find()
	}
	// Fail closed after a cache expires, even if a refresh failed or is throttled.
	if v.config.JWKSURL != "" && (v.fetched.IsZero() || now.Sub(v.fetched) >= time.Hour) {
		return nil, errors.New("JWKS unavailable")
	}
	if k == nil {
		return nil, errors.New("unknown key")
	}
	return k, nil
}

func (v *JWTValidator) validate(ctx context.Context, raw string) (credential, error) {
	var zero credential
	if len(raw) > 16384 {
		return zero, errors.New("token too large")
	}
	token, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256, jose.ES256})
	if err != nil || len(token.Headers) != 1 || token.Headers[0].KeyID == "" {
		return zero, errors.New("invalid token")
	}
	h := token.Headers[0]
	key, err := v.key(ctx, h.KeyID, h.Algorithm)
	if err != nil {
		return zero, err
	}
	var registered jwt.Claims
	var claims map[string]json.RawMessage
	if err = token.Claims(key, &registered, &claims); err != nil || registered.Expiry == nil {
		return zero, errors.New("invalid claims")
	}
	if err = registered.ValidateWithLeeway(jwt.Expected{Issuer: v.config.Issuer, AnyAudience: jwt.Audience{v.config.Audience}, Time: time.Now()}, v.config.ClockSkew); err != nil {
		return zero, err
	}
	var tenant string
	if json.Unmarshal(claims[v.config.TenantClaim], &tenant) != nil || strings.TrimSpace(tenant) == "" {
		return zero, errors.New("missing tenant")
	}
	var roles []string
	if rawRoles, present := claims[v.config.RolesClaim]; present && json.Unmarshal(rawRoles, &roles) != nil {
		return zero, errors.New("invalid roles")
	}
	var mapped []string
	for _, role := range roles {
		mapped = append(mapped, v.config.RoleScopes[role]...)
	}
	return credential{tenant: tenant, scopes: "," + strings.Join(mapped, ",") + ","}, nil
}

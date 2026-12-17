package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

func configureJWT(issuer, audience, url, file, tenant, roles, scopes string) (*apiv1.JWTValidator, error) {
	if issuer == "" && audience == "" && url == "" && file == "" && tenant == "" && roles == "" && scopes == "" {
		return nil, nil
	}
	if url != "" && file != "" {
		return nil, fmt.Errorf("invalid JWT configuration: choose one JWKS source")
	}
	cfg := apiv1.JWTConfig{Issuer: issuer, Audience: audience, JWKSURL: url, TenantClaim: tenant, RolesClaim: roles}
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("JWT JWKS file: %w", err)
		}
		cfg.StaticJWKS = data
	}
	if scopes != "" {
		if err := json.Unmarshal([]byte(scopes), &cfg.RoleScopes); err != nil || cfg.RoleScopes == nil {
			return nil, fmt.Errorf("invalid JWT role scopes: expected JSON object mapping roles to scope arrays")
		}
	}
	validator, err := apiv1.NewJWTValidator(cfg)
	if err != nil {
		return nil, fmt.Errorf("JWT configuration: %w", err)
	}
	return validator, nil
}

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"reflect"
	"strconv"
	"time"
)

// Pointer fields distinguish an omitted setting from an explicit zero value.
type fileConfig struct {
	LogFormat               *string `json:"log-format"`
	LogLevel                *string `json:"log-level"`
	CoAP                    *string `json:"coap"`
	CoAPS                   *string `json:"coaps"`
	AdvertiseCoAP           *string `json:"advertise-coap"`
	AdvertiseCoAPS          *string `json:"advertise-coaps"`
	ServerCertificate       *string `json:"server-certificate"`
	ServerKey               *string `json:"server-key"`
	TCP                     *string `json:"tcp"`
	MQTTBroker              *string `json:"mqtt-broker"`
	MQTTPrefix              *string `json:"mqtt-prefix"`
	MQTTTrustBrokerACL      *bool   `json:"mqtt-trust-broker-acl"`
	HTTP                    *string `json:"http"`
	Metrics                 *bool   `json:"metrics"`
	TimeSeries              *bool   `json:"timeseries"`
	JobTickInterval         *string `json:"job-tick-interval"`
	Store                   *string `json:"store"`
	PostgresMaxConns        *int    `json:"postgres-max-conns"`
	PostgresCallTimeout     *string `json:"postgres-call-timeout"`
	EventLogMaxEvents       *int    `json:"event-log-max-events"`
	EventLogMaxBytes        *int    `json:"event-log-max-bytes"`
	AdmissionURL            *string `json:"admission-url"`
	AdmissionTimeout        *string `json:"admission-timeout"`
	AdmissionRequestKeyRef  *string `json:"admission-request-key-ref"`
	AdmissionResponseKeyRef *string `json:"admission-response-key-ref"`
	AdmissionPGMaxConns     *int    `json:"admission-postgres-max-conns"`
	Prefix                  *string `json:"prefix"`
	APIKeys                 *string `json:"api-keys"`
	JWTIssuer               *string `json:"jwt-issuer"`
	JWTAudience             *string `json:"jwt-audience"`
	JWTJWKSURL              *string `json:"jwt-jwks-url"`
	JWTJWKSFile             *string `json:"jwt-jwks-file"`
	JWTTenantClaim          *string `json:"jwt-tenant-claim"`
	JWTRolesClaim           *string `json:"jwt-roles-claim"`
	JWTRoleScopes           *string `json:"jwt-role-scopes"`
	BSCoAP                  *string `json:"bs-coap"`
	BSCoAPS                 *string `json:"bs-coaps"`
	BSHTTP                  *string `json:"bs-http"`
	CID                     *int    `json:"cid"`
	BlockSize               *int    `json:"block-size"`
	MaxPendingHandshakes    *int    `json:"max-pending-handshakes"`
	MaxUnregisteredPeers    *int    `json:"max-unregistered-peers"`
	MaxConcurrentAdmissions *int    `json:"max-concurrent-admissions"`
	UDPTransport            *string `json:"udp-transport"`
	FWDir                   *string `json:"fw-dir"`
	FWCoAP                  *string `json:"fw-coap"`
	FWCoAPS                 *string `json:"fw-coaps"`
	AdvertiseFWCoAP         *string `json:"advertise-fw-coap"`
	AdvertiseFWCoAPS        *string `json:"advertise-fw-coaps"`
	Verbose                 *bool   `json:"v"`
}

// applyConfig runs after flag parsing, preserving every explicitly set flag.
func applyConfig(fs *flag.FlagSet, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("config %q: %w", path, err)
	}
	defer f.Close()
	decoder := json.NewDecoder(f)
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		return fmt.Errorf("config %q: %w", path, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return fmt.Errorf("config %q: expected JSON object", path)
	}
	for name, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("config %q: %s must not be null", path, name)
		}
	}
	var cfg fileConfig
	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&cfg); err != nil {
		return fmt.Errorf("config %q: %w", path, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("config %q: multiple JSON values", path)
		}
		return fmt.Errorf("config %q: %w", path, err)
	}
	explicit := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	v := reflect.ValueOf(cfg)
	typ := v.Type()
	// Validate duration flag values before setting any flag: flag.Duration's Set
	// resets its value on parse failure, and earlier flags may already be set.
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"job-tick-interval", cfg.JobTickInterval},
		{"admission-timeout", cfg.AdmissionTimeout},
		{"postgres-call-timeout", cfg.PostgresCallTimeout},
	} {
		if field.value != nil && !explicit[field.name] {
			if _, err := time.ParseDuration(*field.value); err != nil {
				return fmt.Errorf("config %q: %s: %w", path, field.name, err)
			}
		}
	}
	for i := 0; i < v.NumField(); i++ {
		name := typ.Field(i).Tag.Get("json")
		value := v.Field(i)
		if value.IsNil() || explicit[name] {
			continue
		}
		value = value.Elem()
		var s string
		switch value.Kind() {
		case reflect.String:
			s = value.String()
		case reflect.Bool:
			s = strconv.FormatBool(value.Bool())
		case reflect.Int:
			s = strconv.FormatInt(value.Int(), 10)
		}
		if err := fs.Set(name, s); err != nil {
			return fmt.Errorf("config %q: %s: %w", path, name, err)
		}
	}
	return nil
}

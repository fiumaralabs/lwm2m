// Command lwm2md runs the LwM2M server: CoAP over UDP (NoSec) and DTLS
// (PSK/X.509 per the security store, Connection ID on), optionally CoAP
// over TCP, and the Leshan-compatible REST API (package leshanapi), so the
// Zephyr interop harness can drive it as it drives the Leshan demo server.
//
// It also runs a Bootstrap-Server (package bootstrap) with Leshan's
// bootstrap demo REST (zephyr-interop.md §4.2) on its own port, as
// leshan-bsserver-demo does.
//
//	go run ./cmd/lwm2md -coap :5683 -coaps :5684 -http :8080 \
//		-bs-coap :5783 -bs-coaps :5784 -bs-http :8081
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/bootstrap"
	_ "github.com/fiumaralabs/lwm2m/codec/all"
	"github.com/fiumaralabs/lwm2m/fota"
	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/internal/firmwareowner"
	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/model"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/fiumaralabs/lwm2m/transport/mqtt"
	"github.com/fiumaralabs/lwm2m/webhooks"
)

// validateAtomicSecurity refuses a device/security pair without a shared transaction boundary.
func validateAtomicSecurity(devices store.Devices, security server.SecurityStore) error {
	if wrapped, ok := security.(*coap.RevokingSecurityStore); ok {
		security = wrapped.SecurityStore
	}
	owner, ok := devices.(interface {
		OwnsSecurity(server.SecurityStore) bool
	})
	if !ok || !owner.OwnsSecurity(security) {
		return errors.New("device and security stores do not share an atomic boundary")
	}
	return nil
}

func newDaemon(cfg server.Config, api *leshanapi.API, keys apiv1.Keys, stores ...store.Devices) (*server.Server, http.Handler, *operations.Executor, *webhooks.Dispatcher) {
	return newDaemonWithTimeSeries(cfg, api, keys, true, stores...)
}

func bootstrapSessions(stores ...store.Devices) apiv1.BootstrapSessionStore {
	if len(stores) > 0 {
		if durable, ok := stores[0].(*sqlite.Devices); ok {
			return durable.BootstrapSessions()
		}
		if durable, ok := stores[0].(*postgresDevices); ok {
			return durable.db.BootstrapSessions()
		}
	}
	return apiv1.NewMemoryBootstrapSessionStore()
}

func newDaemonWithTimeSeries(cfg server.Config, api *leshanapi.API, keys apiv1.Keys, enabled bool, stores ...store.Devices) (*server.Server, http.Handler, *operations.Executor, *webhooks.Dispatcher) {
	return newDaemonWithSessions(cfg, api, keys, enabled, bootstrapSessions(stores...), stores...)
}

func newDaemonWithSessions(cfg server.Config, api *leshanapi.API, keys apiv1.Keys, enabled bool, sessions apiv1.BootstrapSessionStore, stores ...store.Devices) (*server.Server, http.Handler, *operations.Executor, *webhooks.Dispatcher) {
	return newDaemonWithRunner(cfg, api, keys, enabled, sessions, nil, stores...)
}

func newDaemonWithAdmission(cfg server.Config, api *leshanapi.API, keys apiv1.Keys, enabled bool, sessions apiv1.BootstrapSessionStore, runner *apiv1.JobRunner, hook *admissionHook, devices store.Devices, info ...daemonInfo) (*server.Server, http.Handler, *operations.Executor, *webhooks.Dispatcher) {
	return newDaemonWithAdmissionEST(cfg, api, keys, enabled, sessions, runner, hook, devices, nil, nil, info...)
}

func newDaemonWithAdmissionEST(cfg server.Config, api *leshanapi.API, keys apiv1.Keys, enabled bool, sessions apiv1.BootstrapSessionStore, runner *apiv1.JobRunner, hook *admissionHook, devices store.Devices, configs apiv1.ESTConfigStore, wakeJobs func(), info ...daemonInfo) (*server.Server, http.Handler, *operations.Executor, *webhooks.Dispatcher) {
	if hook != nil {
		registrations, ok := cfg.Store.(Registrations)
		if durable, sqliteDevices := devices.(*sqlite.Devices); sqliteDevices {
			registrations, ok = durable.Registrations(), true
		}
		if !ok {
			panic("admission requires a durable registration store")
		}
		cfg.Store = newAdmittingRegistrations(registrations, hook)
	}
	var advertised daemonInfo
	if len(info) != 0 {
		advertised = info[0]
	}
	return newDaemonWithInfo(cfg, api, keys, enabled, sessions, runner, advertised, configs, wakeJobs, devices)
}

func newDaemonWithRunner(cfg server.Config, api *leshanapi.API, keys apiv1.Keys, enabled bool, sessions apiv1.BootstrapSessionStore, runner *apiv1.JobRunner, stores ...store.Devices) (*server.Server, http.Handler, *operations.Executor, *webhooks.Dispatcher) {
	return newDaemonWithInfo(cfg, api, keys, enabled, sessions, runner, daemonInfo{}, nil, nil, stores...)
}

func newDaemonWithInfo(cfg server.Config, api *leshanapi.API, keys apiv1.Keys, enabled bool, sessions apiv1.BootstrapSessionStore, runner *apiv1.JobRunner, info daemonInfo, configs apiv1.ESTConfigStore, wakeJobs func(), stores ...store.Devices) (*server.Server, http.Handler, *operations.Executor, *webhooks.Dispatcher) {
	if info.endpoints == nil {
		info.endpoints = map[string]map[string]string{}
	}
	var devices store.Devices = &memory.Devices{}
	if len(stores) > 0 {
		devices = stores[0]
	}
	if cfg.Store == nil {
		cfg.Store = server.NewMemoryStore()
	}
	if _, memoryMode := devices.(*memory.Devices); memoryMode {
		if registrations, ok := cfg.Store.(*server.MemoryStore); ok {
			cfg.Store = newMemoryReceiptRegistrations(registrations)
		}
	}
	if cfg.Security == nil {
		switch d := devices.(type) {
		case *memory.Devices:
			cfg.Security = d.Security()
		case *sqlite.Devices:
			cfg.Security = d.Security()
		case *postgresDevices:
			cfg.Security = d.db.Security()
		}
	}
	var auditStore apiv1.AuditStore = &apiv1.MemoryAuditStore{}
	var operationStore operations.Operations = memory.NewOperations()
	var events store.Events = &memory.Events{MaxEvents: info.eventLogMaxEvents, MaxBytes: info.eventLogMaxBytes}
	var observationStore apiv1.ObservationDeliveryStore = &memory.Observations{}
	var jobStore apiv1.JobStore
	firmwareStore := info.firmware
	var firmwareUpdates apiv1.FirmwareUpdateStore
	var hooks store.Webhooks = &memory.Webhooks{}
	var deliveryStore store.WebhookDeliveries
	var settings store.Settings
	var models apiv1.ModelStore
	var profiles apiv1.DeviceProfileStore
	estConfigs := configs
	var trustAnchors apiv1.TrustAnchorStore
	var estRotator apiv1.ESTIssuerRotator
	if durable, ok := devices.(*sqlite.Devices); ok {
		keys = keys.WithStore(durable.APIKeys())
		auditStore = durable.Audit()
		operationStore = durable.Operations()
		events = durable.Events()
		observationStore = durable.Observations()
		jobStore = durable.Jobs()
		if firmwareStore == nil {
			firmwareStore = durable.Firmware()
		}
		firmwareUpdates = durable.FirmwareUpdates()
		hooks = durable.Webhooks()
		deliveryStore = durable.WebhookDeliveries()
		settings = durable.Settings()
		models = durable.Models()
		profiles = durable.DeviceProfiles()
		estConfigs = durable.ESTConfigs()
		anchors := durable.TrustAnchors(0)
		trustAnchors = anchors
		estRotator = anchors
	}
	if durable, ok := devices.(*postgresDevices); ok {
		keys = keys.WithStore(durable.db.APIKeys())
		auditStore = durable.db.Devices().Audit()
		jobStore = durable.db.Jobs()
		firmwareUpdates = durable.db.FirmwareUpdates()
		models = durable.db.Models()
		profiles = durable.db.DeviceProfiles()
		estConfigs = durable.db.ESTConfigs()
		anchors := durable.db.Devices().TrustAnchors(0)
		trustAnchors = anchors
		estRotator = anchors.(apiv1.ESTIssuerRotator)
		if firmwareStore == nil {
			firmwareStore = durable.db.Firmware()
		}
		operationStore = durable.db.Operations()
		events = durable.db.Events()
		observationStore = durable.db.Observations()
		hooks = durable.db.Webhooks()
		deliveryStore = durable.db.WebhookDeliveries()
		settings = durable.db.Settings()
	}
	if deliveryStore == nil {
		var memoryDeliveries *memory.WebhookDeliveries
		hooks, memoryDeliveries = memory.NewWebhookDeliveryStores(hooks)
		deliveryStore = memoryDeliveries
	}
	deliveries := obs.Process.WebhookDeliveries(deliveryStore)
	var executor *operations.Executor
	var observations *apiv1.ObservationDelivery
	var state store.State = &memory.State{}
	if durable, ok := devices.(*sqlite.Devices); ok {
		state = durable.State()
	}
	if durable, ok := devices.(*postgresDevices); ok {
		state = durable.db.State()
	}
	var series apiv1.TimeSeriesStore
	if enabled {
		series = apiv1.NewMemoryTimeSeriesStore()
		if durable, ok := devices.(*sqlite.Devices); ok {
			series = durable.TimeSeries()
		}
		if durable, ok := devices.(*postgresDevices); ok {
			series = durable.db.TimeSeries()
		}
	}

	onQueued := cfg.OnQueued
	cfg.OnQueued = func(r *server.Registration) {
		executor.HandleQueued(r)
		if onQueued != nil {
			onQueued(r)
		}
	}
	onEvent := cfg.OnEvent
	var deviceEvents func(server.Event)
	// The optional callback permits tests to inject persistence failures before effects.
	beforeNotificationPersist := cfg.OnNotificationPersist
	cfg.OnNotificationPersist = func(n server.Notification) error {
		if beforeNotificationPersist != nil {
			if err := beforeNotificationPersist(n); err != nil {
				return err
			}
		}
		return observations.PersistNotification(n)
	}
	// It stops at the first failure: the device sends all values again, and
	// those already stored would be stored twice.
	cfg.OnSendPersist = func(sent server.SendReceived) error {
		if series != nil {
			received := time.Now().UTC()
			for _, n := range sent.Nodes {
				if n.Kind != lwm2m.KindValue || (!n.Path.IsResource() && !n.Path.IsResourceInstance()) || n.Prefix != "" {
					continue
				}
				var value any
				switch n.Value.Type {
				case lwm2m.TypeInteger:
					value = n.Value.Int
				case lwm2m.TypeUnsigned:
					value = n.Value.Uint
				case lwm2m.TypeFloat:
					if math.IsNaN(n.Value.Float) || math.IsInf(n.Value.Float, 0) {
						continue // a time series cannot hold it, now or later
					}
					value = n.Value.Float
				case lwm2m.TypeBoolean:
					value = n.Value.Bool
				default:
					continue
				}
				at := received
				if n.HasTime {
					seconds, fraction := math.Modf(n.Time)
					at = time.Unix(int64(seconds), int64(fraction*1e9)).UTC()
				}
				if err := series.Append("default", sent.Registration.Endpoint, n.Path.String(), at, value); err != nil {
					return fmt.Errorf("time series append: %w", err)
				}
			}
		}
		format := map[string]string{"application/senml+json": "senml-json", "application/senml+cbor": "senml-cbor", "application/vnd.oma.lwm2m+cbor": "lwm2m-cbor"}[sent.ContentFormat.Canonical().String()]
		body, err := json.Marshal(map[string]any{"format": format, "values": operations.ObservationValues(sent.Nodes)})
		if err != nil {
			return fmt.Errorf("encode send event: %w", err)
		}
		now := time.Now().UTC()
		if err := state.Record(operations.Operation{Tenant: "default", Device: sent.Registration.Endpoint, Type: "send", Status: operations.Succeeded, CompletedAt: &now, Result: body}); err != nil {
			return fmt.Errorf("record send values: %w", err)
		}
		if _, err := events.Append("default", "lwm2m.send", sent.Registration.Endpoint, body); err != nil {
			return fmt.Errorf("append send event: %w", err)
		}
		return nil
	}
	cfg.OnEvent = func(e server.Event) {
		switch event := e.(type) {
		case server.Registered:
			obs.Process.Registration("register")
		case server.Updated:
			obs.Process.Registration("update")
		case server.Deregistered:
			switch event.Reason {
			case server.ReasonExpired:
				obs.Process.Registration("expired")
			case server.ReasonDeregistered, server.ReasonRemoved:
				obs.Process.Registration("deregister")
			}
		}
		deviceEvents(e)
		if _, ok := e.(server.Notification); !ok {
			observations.HandleEvent(e)
		}
		registrationEvent(events, e)
		executor.HandleEvent(e)
		if onEvent != nil {
			onEvent(e)
		}
	}
	srv := server.New(cfg)
	observations = apiv1.NewObservationDelivery(srv, observationStore, state, events, "default")
	executor = operations.NewExecutor(srv, operationStore, operations.ExecutorOptions{State: state, OnTerminalDuration: func(kind string, status operations.Status, duration time.Duration) {
		obs.Process.OperationDuration(kind, string(status), duration)
		if wakeJobs != nil {
			wakeJobs()
		}
	}})
	api.Attach(srv)
	bootstrapCredentials := apiv1.NewMemoryBootstrapCredentialStore()
	if durable, ok := devices.(*sqlite.Devices); ok {
		bootstrapCredentials = durable.BootstrapCredentials()
	}
	if durable, ok := devices.(*postgresDevices); ok {
		bootstrapCredentials = durable.db.BootstrapCredentials()
	}
	deviceCreates, _ := devices.(store.DeviceCreateStore)
	var oscoreCredentials store.OSCORECredentials
	if durable, ok := devices.(*sqlite.Devices); ok {
		oscoreCredentials = sqlite.OSCORECredentials(durable)
	}
	if durable, ok := devices.(*postgresDevices); ok {
		oscoreCredentials = durable.db.OSCORECredentials()
	}
	var receipts apiv1.UplinkReceiptStore
	if registrations, ok := cfg.Store.(*admittingRegistrations); ok && registrations.hook != nil {
		if store := registrations.hook.store(); store != nil {
			receipts = store
		}
	}
	var watermark apiv1.UplinkWatermarkStore
	if receipts != nil {
		if durable, ok := devices.(uplinkWatermarkStore); ok {
			watermark = durable
		}
	}
	// Bootstrap transport does not use the native bootstrap credential store.
	native, eventsAdapter := apiv1.NewWithDeviceEvents(apiv1.Options{JWT: info.jwt, UplinkWatermark: watermark, UplinkReceipts: receipts, InvalidateOSCORE: info.invalidateOSCORE, OSCORECredentials: oscoreCredentials, WebhookDeliveries: deliveries, JobRunner: runner, ESTConfigs: estConfigs, ESTIssuerRotator: estRotator, TrustAnchors: trustAnchors, BootstrapCredentials: bootstrapCredentials, Jobs: jobStore, BootstrapSessions: sessions, DeviceProfiles: profiles, Firmware: firmwareStore, FirmwareUpdates: firmwareUpdates, Gateway: daemonGateway{server: srv, tenant: "default"}, Models: models, Settings: settings, TimeSeries: series, AuditOptions: apiv1.AuditOptions{Audit: auditStore}, Observations: observations, State: state, EventOptions: apiv1.EventOptions{Events: events}, Webhooks: hooks, Operations: operationStore, Executor: executor, Devices: devices, DeviceCreates: deviceCreates, Server: srv, ServerTenant: "default", Keys: keys, Version: "dev",
		LwM2MVersions: []string{"1.0", "1.1", "1.2"}, Capabilities: map[string]bool{"est": info.est, "oscore": info.oscore},
		Endpoints: info.endpoints, ServerCertificate: info.certificate, FirmwareBaseURIs: info.firmwareBaseURIs})
	deviceEvents = eventsAdapter
	return srv, native, executor, webhooks.New("default", events, hooks, devices, webhooks.Options{Deliveries: deliveries})
}

// Expiration is a Deregistered event with ReasonExpired, not a distinct type.
func registrationEvent(events store.Events, e server.Event) {
	var r *server.Registration
	var kind string
	var body []byte
	var err error
	switch e := e.(type) {
	case server.Registered:
		r, kind = e.Registration, "lwm2m.registration.created"
		// Register and Update mark the session awake before emitting the event.
		body, err = apiv1.AppendRegistrationView(append(make([]byte, 0, 1024), `{"registration":`...), r, true)
		if err == nil {
			body, err = apiv1.AppendRegistrationView(append(body, `,"replaced":`...), e.Replaced, false)
		}
		body = append(body, '}')
	case server.Updated:
		r, kind = e.Registration, "lwm2m.registration.updated"
		body, err = apiv1.AppendRegistrationUpdate(make([]byte, 0, 1024), r, &e.Previous)
	case server.Deregistered:
		r, kind = e.Registration, "lwm2m.registration.deleted"
		body = append(append(make([]byte, 0, 1024), `{"reason":"`...), e.Reason.String()...)
		body, err = apiv1.AppendRegistrationView(append(body, `","registration":`...), r, false)
		body = append(body, '}')
	default:
		return
	}
	if err != nil {
		return // a time outside years 0 to 9999 has no JSON form
	}
	if _, err := events.Append("default", kind, r.Endpoint, body); err != nil {
		log.Printf("append registration event: %v", err)
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "backup" {
		if err := runBackup(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	coapAddr := flag.String("coap", ":5683", "CoAP/UDP (NoSec) address; empty disables")
	coaps := flag.String("coaps", ":5684", "CoAP/DTLS address; empty disables")
	advertiseCoAP := flag.String("advertise-coap", "", "device-facing CoAP URI to advertise")
	advertiseCoAPS := flag.String("advertise-coaps", "", "device-facing CoAPS URI to advertise")
	serverCertificate := flag.String("server-certificate", "", "path to public PEM certificate chain for /v1/info")
	serverKey := flag.String("server-key", "", "path to PEM private key for the DTLS server certificate")
	tcp := flag.String("tcp", "", "CoAP/TCP address (RFC 8323); empty disables")
	mqttBroker := flag.String("mqtt-broker", "", "MQTT broker URI; empty disables")
	mqttPrefix := flag.String("mqtt-prefix", "", "MQTT topic prefix")
	mqttTrust := flag.Bool("mqtt-trust-broker-acl", false, "trust the broker to bind publisher principals to endpoint topics")
	httpAddr := flag.String("http", ":8080", "Leshan-compatible REST address; empty disables")
	metrics := flag.Bool("metrics", true, "expose Prometheus metrics on /metrics")
	timeSeries := flag.Bool("timeseries", true, "enable time series (persistent with SQLite)")
	jobInterval := flag.Duration("job-tick-interval", time.Second, "fleet job runner tick interval")
	jobRecoveryInterval := flag.Duration("job-claim-recovery-interval", 10*time.Second, "expired fleet job claim recovery interval")
	storeFlag := flag.String("store", "memory", "device metadata and operations store: memory, sqlite:<path> or postgres:<dsn>")
	postgresMaxConns := flag.Int("postgres-max-conns", postgres.DefaultMaxConns, "maximum PostgreSQL connections for all stores except admission (at least 2)")
	postgresCallTimeout := flag.Duration("postgres-call-timeout", postgres.DefaultCallTimeout, "longest wait for a PostgreSQL connection or answer, for all stores (at least 1s)")
	eventLogMaxEvents := flag.Int("event-log-max-events", memory.DefaultMaxEvents, "maximum events per tenant in the in-memory event log; the oldest are dropped first")
	eventLogMaxBytes := flag.Int("event-log-max-bytes", memory.DefaultMaxEventBytes, "approximate maximum bytes per tenant in the in-memory event log; the oldest events are dropped first")
	admissionURL := flag.String("admission-url", "", "optional HTTPS admission decision URL; empty disables")
	admissionTimeout := flag.Duration("admission-timeout", 5*time.Second, "admission decision timeout (at most 30s)")
	admissionRequestKeyRef := flag.String("admission-request-key-ref", "", "environment variable name for the admission request signing key")
	admissionResponseKeyRef := flag.String("admission-response-key-ref", "", "environment variable name for the admission response signing key")
	admissionPostgresMaxConns := flag.Int("admission-postgres-max-conns", defaultAdmissionPostgresMaxConns, "maximum PostgreSQL connections for admission, in addition to the other stores (at least 1)")
	registrationStore := flag.String("registration-store", "memory", "registration store: memory, sqlite (requires -store=sqlite:<path>) or postgres (requires -store=postgres:<dsn>)")
	prefix := flag.String("prefix", "/api", "REST mount point")
	keyFile := flag.String("api-keys", "", "native /v1 API key file; empty denies all requests")
	jwtIssuer := flag.String("jwt-issuer", "", "trusted JWT issuer")
	jwtAudience := flag.String("jwt-audience", "", "trusted JWT audience")
	jwtURL := flag.String("jwt-jwks-url", "", "JWT public JWKS URL")
	jwtFile := flag.String("jwt-jwks-file", "", "JWT public JWKS file")
	jwtTenant := flag.String("jwt-tenant-claim", "", "JWT tenant claim name")
	jwtRoles := flag.String("jwt-roles-claim", "", "JWT roles claim name")
	jwtScopes := flag.String("jwt-role-scopes", "", "JSON object mapping JWT roles to scope arrays")
	bsCoap := flag.String("bs-coap", ":5783", "Bootstrap-Server CoAP/UDP address; empty disables")
	bsCoaps := flag.String("bs-coaps", ":5784", "Bootstrap-Server CoAP/DTLS address; empty disables")
	bsHTTP := flag.String("bs-http", ":8081", "Leshan-compatible bootstrap REST address; empty disables")
	cidLen := flag.Int("cid", 6, "DTLS Connection ID length (Leshan demo default 6); 0 disables")
	blockSize := flag.Int("block-size", 512, "CoAP block-wise transfer size in bytes (power of two, 16 to 1024)")
	maxPendingHandshakes := flag.Int("max-pending-handshakes", dtlscoap.DefaultMaxPendingHandshakes, "maximum unfinished DTLS handshakes per listener; at the limit the oldest is cancelled")
	maxUnregisteredPeers := flag.Int("max-unregistered-peers", coap.DefaultMaxUnregisteredPeers, "maximum addresses or DTLS sessions without a registration per device-management CoAP listener; at the limit the longest idle one is closed")
	maxConcurrentAdmissions := flag.Int("max-concurrent-admissions", server.DefaultMaxConcurrentAdmissions, "maximum Registers in the admission service or the registration store at the same time; further ones wait up to 60 s and then get 5.03")
	udpTransport := flag.String("udp-transport", string(coap.DefaultUDPTransport), "what serves -coap: gocoap, or lean, which is unfinished and for benchmarks only (see doc/config.md)")
	fwDir := flag.String("fw-dir", "", "serve the files in this directory for firmware pull (/5/0/1 = coap[s]://host:port/<name>)")
	fwCoap := flag.String("fw-coap", ":5693", "firmware CoAP/UDP address; enabled with -fw-dir or explicit address")
	fwCoaps := flag.String("fw-coaps", ":5694", "firmware CoAP/DTLS address (server PSKs); enabled with -fw-dir or explicit address")
	advertiseFWCoap := flag.String("advertise-fw-coap", "", "public firmware CoAP origin")
	advertiseFWCoaps := flag.String("advertise-fw-coaps", "", "public firmware CoAPS origin")
	verbose := flag.Bool("v", false, "log registration, notification and bootstrap events")
	configPath := flag.String("config", "", "load settings from a JSON file")
	logFormat := flag.String("log-format", "text", "log format: text or json")
	logLevel := flag.String("log-level", "info", "minimum log level: debug, info, warn, or error")
	flag.Parse()
	if *configPath != "" {
		if err := applyConfig(flag.CommandLine, *configPath); err != nil {
			log.Fatal(err)
		}
	}
	if err := configureLogging(*logFormat, *logLevel); err != nil {
		log.Fatal(err)
	}
	if *blockSize < 16 || *blockSize > 1024 || *blockSize&(*blockSize-1) != 0 {
		log.Fatal("block-size must be a power of two between 16 and 1024")
	}
	if *maxPendingHandshakes <= 0 {
		log.Fatal("max-pending-handshakes must be positive")
	}
	if *maxUnregisteredPeers <= 0 {
		log.Fatal("max-unregistered-peers must be positive")
	}
	if *maxConcurrentAdmissions <= 0 {
		log.Fatal("max-concurrent-admissions must be positive")
	}
	if t := coap.UDPTransport(*udpTransport); t != coap.UDPGoCoAP && t != coap.UDPLean {
		log.Fatal("udp-transport must be gocoap or lean")
	}
	if *eventLogMaxEvents <= 0 || *eventLogMaxBytes <= 0 {
		log.Fatal("event-log-max-events and event-log-max-bytes must be positive")
	}
	if *postgresMaxConns < 2 {
		log.Fatal("postgres-max-conns must be at least 2")
	}
	if *postgresCallTimeout < time.Second {
		log.Fatal("postgres-call-timeout must be at least 1s")
	}
	if *jobRecoveryInterval <= 0 {
		log.Fatal("job-claim-recovery-interval must be positive")
	}
	if *jobInterval <= 0 {
		log.Fatal("job-tick-interval must be positive")
	}
	info, err := advertisedInfo(*coapAddr, *coaps, *advertiseCoAP, *advertiseCoAPS, *serverCertificate)
	if err != nil {
		log.Fatal(err)
	}
	info.jwt, err = configureJWT(*jwtIssuer, *jwtAudience, *jwtURL, *jwtFile, *jwtTenant, *jwtRoles, *jwtScopes)
	if err != nil {
		log.Fatal(err)
	}
	info.est = *coaps != ""
	info.eventLogMaxEvents, info.eventLogMaxBytes = *eventLogMaxEvents, *eventLogMaxBytes
	fwUDPEnabled, fwDTLSEnabled := *fwDir != "", *fwDir != ""
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "fw-coap" {
			fwUDPEnabled = true
		}
		if f.Name == "fw-coaps" {
			fwDTLSEnabled = true
		}
	})
	info.firmwareBaseURIs, err = firmwareOrigins(fwUDPEnabled, fwDTLSEnabled, *fwCoap, *fwCoaps, *advertiseFWCoap, *advertiseFWCoaps)
	if err != nil {
		log.Fatal(err)
	}
	hook, err := buildAdmissionHook(admissionSettings{URL: *admissionURL, Timeout: *admissionTimeout, RequestKeyRef: *admissionRequestKeyRef, ResponseKeyRef: *admissionResponseKeyRef, PostgresMaxConns: *admissionPostgresMaxConns, PostgresCallTimeout: *postgresCallTimeout}, *storeFlag)
	if err != nil {
		log.Fatal(err)
	}
	defer hook.Close()
	if *registrationStore == "sqlite" && !strings.HasPrefix(*storeFlag, "sqlite:") {
		log.Fatal("-registration-store=sqlite requires -store=sqlite:<path>")
	}
	if *registrationStore == "postgres" && !strings.HasPrefix(*storeFlag, "postgres:") {
		log.Fatal("-registration-store=postgres requires -store=postgres:<dsn>")
	}
	var devices store.Devices = &memory.Devices{}
	if strings.HasPrefix(*storeFlag, "sqlite:") && strings.TrimPrefix(*storeFlag, "sqlite:") != "" {
		durable, err := sqlite.Open(strings.TrimPrefix(*storeFlag, "sqlite:"))
		if err != nil {
			log.Fatal(err)
		}
		defer durable.Close()
		if err := recoverObservations(strings.TrimPrefix(*storeFlag, "sqlite:")); err != nil {
			log.Fatal(err)
		}
		devices = durable
	} else if strings.HasPrefix(*storeFlag, "postgres:") && strings.TrimPrefix(*storeFlag, "postgres:") != "" {
		db, err := postgres.OpenDB(strings.TrimPrefix(*storeFlag, "postgres:"))
		if err != nil {
			log.Fatal("cannot open PostgreSQL store")
		}
		defer db.Close()
		db.SetMaxConns(*postgresMaxConns)
		db.SetCallTimeout(*postgresCallTimeout)
		devices = &postgresDevices{Devices: db.Devices(), db: db}
	} else if *storeFlag != "memory" {
		log.Fatal("invalid -store: expected memory, sqlite:<path> or postgres:<dsn>")
	}
	if hook != nil && *registrationStore != "sqlite" && *registrationStore != "postgres" {
		log.Fatal("admission requires -registration-store=sqlite or -registration-store=postgres")
	}
	var registrations server.Store
	switch *registrationStore {
	case "memory":
	case "sqlite":
		durable, ok := devices.(*sqlite.Devices)
		if !ok {
			log.Fatal("-registration-store=sqlite requires -store=sqlite:<path>")
		}
		registrations = durable.Registrations()
	case "postgres":
		durable, ok := devices.(*postgresDevices)
		if !ok {
			log.Fatal("-registration-store=postgres requires -store=postgres:<dsn>")
		}
		registrations = durable.db.Registrations()
	default:
		log.Fatal("invalid -registration-store: expected memory, sqlite or postgres")
	}
	var run receiptRun
	var receiptWatermark uplinkWatermarkStore
	uplinkFloor, err := uplinkClockFloor(hook)
	if err != nil {
		log.Fatalf("load uplink receipt clock floor: %v", err)
	}
	if hook != nil {
		receiptWatermark = devices.(uplinkWatermarkStore) // Every durable device store has one.
		_, persisted, err := receiptWatermark.UplinkWatermark(context.Background())
		if err != nil {
			log.Fatalf("load receipt watermark: %v", err)
		}
		if persisted.After(uplinkFloor) {
			uplinkFloor = persisted
		}
		run, err = hook.openRun(context.Background())
		if err != nil {
			log.Fatalf("open receipt run: %v", err)
		}
	}
	var keys apiv1.Keys
	if *keyFile != "" {
		f, err := os.Open(*keyFile)
		if err != nil {
			log.Fatal("cannot open API key file")
		}
		keys, err = apiv1.LoadKeys(f)
		_ = f.Close()
		if err != nil {
			log.Fatal(err)
		}
	}

	models := server.NewModels(model.Default())
	var leshanOSCORE store.OSCORECredentials
	if durable, ok := devices.(*sqlite.Devices); ok {
		leshanOSCORE = sqlite.OSCORECredentials(durable)
	}
	if durable, ok := devices.(*postgresDevices); ok {
		leshanOSCORE = durable.db.OSCORECredentials()
	}
	api := leshanapi.New(leshanapi.Options{Prefix: *prefix, Schema: models.Schema, ServerCertificate: info.certificateLeaf,
		OSCORECredentials: leshanOSCORE, OSCORETenant: "default", InvalidateOSCORE: func(ep string) {
			if info.invalidateOSCORE != nil {
				info.invalidateOSCORE(ep)
			}
		}})
	// Schema only, no Validator: like Leshan, writes go to the device and
	// its answer (e.g. 4.05 on a read-only resource, int-256) is reported.
	onEvent := api.OnEvent
	if *verbose {
		onEvent = func(e server.Event) {
			logEvent(e)
			api.OnEvent(e)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if durable, ok := devices.(*postgresDevices); ok {
		context.AfterFunc(ctx, durable.db.BeginShutdown)
	}
	if hook != nil && hook.postgres != nil {
		context.AfterFunc(ctx, hook.postgres.db.BeginShutdown)
	}
	var cb *coap.Binding
	var securityStore server.SecurityStore
	switch d := devices.(type) {
	case *memory.Devices:
		securityStore = d.Security()
	case *sqlite.Devices:
		securityStore = d.Security()
	case *postgresDevices:
		securityStore = d.db.Security()
	default:
		log.Fatal("device store has no shared security store")
	}
	if err := validateAtomicSecurity(devices, securityStore); err != nil {
		log.Fatal(err)
	}
	security := coap.NewRevokingSecurityStore(securityStore, func(id string) { cb.RevokePSKIdentity(id) })
	sessions := bootstrapSessions(devices)
	runner := &apiv1.JobRunner{}
	wakeRunner := make(chan struct{}, 1)
	var recoverClaims func(context.Context) (int, error)
	if durable, ok := devices.(*sqlite.Devices); ok {
		recoverClaims = durable.Jobs().RecoverJobClaimsCount
	}
	if durable, ok := devices.(*postgresDevices); ok {
		recoverClaims = durable.db.Jobs().RecoverJobClaimsCount
	}
	if recoverClaims != nil {
		if count, err := recoverClaims(ctx); err != nil {
			log.Fatalf("recover job claims: %v", err)
		} else if count > 0 {
			wakeRunner <- struct{}{}
		}
	}
	estConfigs := daemonESTConfigs(devices)
	info.firmware = apiv1.NewMemoryFirmwareStore()
	if durable, ok := devices.(*sqlite.Devices); ok {
		info.firmware = durable.Firmware()
	}
	if durable, ok := devices.(*postgresDevices); ok {
		info.firmware = durable.db.Firmware()
	}
	_, info.oscore = devices.(*sqlite.Devices) // The lookup below uses this same store.
	if _, ok := devices.(*postgresDevices); ok {
		info.oscore = true
	}
	info.invalidateOSCORE = func(ep string) { cb.EnableOSCORE().Remove(ep) }
	srv, native, executor, dispatcher := newDaemonWithAdmissionEST(server.Config{Store: registrations, OnEvent: onEvent, Schema: models.Schema, Security: security, BlockSize: *blockSize, MaxConcurrentAdmissions: *maxConcurrentAdmissions, UplinkClockFloor: uplinkFloor}, api, keys, *timeSeries, sessions, runner, hook, devices, estConfigs, func() {
		select {
		case wakeRunner <- struct{}{}:
		default:
		}
	}, info)
	watermarkDone := make(chan struct{})
	go func() {
		defer close(watermarkDone)
		if hook == nil {
			return
		}
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			if err := receiptWatermark.AdvanceUplinkWatermark(ctx, srv.ReceiptLowWatermark(admission.ReceiptDedupWindow)); err != nil && ctx.Err() == nil {
				log.Printf("advance receipt watermark: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	cb = newMetricsBinding(srv, coap.WithMaxPendingHandshakes(*maxPendingHandshakes), coap.WithMaxUnregisteredPeers(*maxUnregisteredPeers), coap.WithUDPTransport(coap.UDPTransport(*udpTransport)))
	if durable, ok := devices.(*sqlite.Devices); ok {
		configureDaemonOSCORE(cb, durable)
	}
	if durable, ok := devices.(*postgresDevices); ok {
		configurePostgresDaemonOSCORE(cb, durable)
	}
	if err := mountEST(cb, srv, devices, estConfigs); err != nil {
		log.Fatalf("mount EST: %v", err)
	}
	if *mqttBroker != "" {
		binding, err := mqtt.New(srv, mqtt.Config{Broker: *mqttBroker, Prefix: *mqttPrefix, TrustBrokerACL: *mqttTrust})
		if err != nil {
			log.Fatalf("MQTT binding: %v", err)
		}
		defer binding.Close()
	}
	if err := dispatcher.Start(ctx); err != nil {
		log.Fatal(err)
	}
	if err := executor.Start(ctx); err != nil {
		log.Fatal(err)
	}
	recoveryDone := make(chan struct{})
	if recoverClaims != nil {
		go func() {
			defer close(recoveryDone)
			ticker := time.NewTicker(*jobRecoveryInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					count, err := recoverClaims(ctx)
					if err != nil && ctx.Err() == nil {
						log.Printf("recover job claims: %v", err)
					} else if count > 0 {
						// Recovery wakes dispatch independently of the normal job tick.
						// Device and operation completion time is not bounded here.
						select {
						case wakeRunner <- struct{}{}:
						default:
						}
					}
				}
			}
		}()
	} else {
		close(recoveryDone)
	}
	runnerDone := make(chan struct{})
	tick := func() {
		var tickErr error
		if err := catchStorePanic(func() { tickErr = runner.Tick(ctx) }); err != nil {
			tickErr = err
		}
		if tickErr != nil && ctx.Err() == nil {
			log.Printf("job runner: %v", tickErr)
		}
	}
	go func() {
		defer close(runnerDone)
		ticker := time.NewTicker(*jobInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				tick()
			case <-wakeRunner:
				tick()
			}
		}
	}()

	listen := func(name, addr string, f func(string) (net.Addr, error)) {
		if addr == "" {
			return
		}
		a, err := f(addr)
		if err != nil {
			log.Fatalf("%s %s: %v", name, addr, err)
		}
		log.Printf("%s listening on %v", name, a)
	}
	if *coapAddr != "" && coap.UDPTransport(*udpTransport) == coap.UDPLean {
		log.Print("udp-transport lean is unfinished. On -coap these do not work yet: requests to devices, notifications, OSCORE, and block-wise requests such as a large Register. A device with OSCORE credentials cannot register there.")
	}
	listen("coap", *coapAddr, func(a string) (net.Addr, error) { return cb.ListenUDP(a) })
	listen("coaps", *coaps, func(a string) (net.Addr, error) {
		modes, err := estCertificateModes(*serverCertificate, *serverKey, devices, estConfigs)
		if err != nil {
			return nil, err
		}
		dc, err := cb.DTLSConfig(modes)
		if err != nil {
			return nil, err
		}
		dc.CIDLength, dc.DisableCID = *cidLen, *cidLen == 0
		return cb.ListenDTLS(a, dc)
	})
	listen("coap+tcp", *tcp, func(a string) (net.Addr, error) { return cb.ListenTCP(a) })

	if fwUDPEnabled || fwDTLSEnabled {
		fs := fota.NewFileServer()
		fs.MaxPendingHandshakes = *maxPendingHandshakes
		defer fs.Close()
		reserved := func(path string, offset, length int64) ([]byte, int64, []byte, bool) {
			tenant, ok := firmwareowner.Lookup(info.firmware, path)
			if !ok {
				return nil, 0, nil, false
			}
			s, ok := info.firmware.(apiv1.FirmwareRangeStore)
			if !ok {
				return nil, 0, nil, false
			}
			data, total, digest, ok := s.ReadFirmwareRange(tenant, strings.TrimPrefix(path, "/fw/"), offset, length)
			etag, err := hex.DecodeString(digest)
			if !ok || err != nil || len(etag) < 8 {
				return nil, 0, nil, false
			}
			return data, total, etag[:8], true
		}
		fs.ReservedContent = func(path string, offset, length int64) (data []byte, total int64, etag []byte, ok bool) {
			if err := catchStorePanic(func() { data, total, etag, ok = reserved(path, offset, length) }); err != nil {
				log.Printf("firmware pull: %v", err)
			}
			return data, total, etag, ok
		}
		if delivery, ok := info.firmware.(apiv1.FirmwareDeliveryStore); ok {
			fs.SetDeliveryMeter(guardedFirmwareOwners{info.firmware}, func(tenant, day string, bytes int64) {
				if err := catchStorePanic(func() { delivery.AddFirmwareDelivery(tenant, day, bytes) }); err != nil {
					log.Printf("firmware delivery usage: %v", err)
				}
			})
		}
		if *fwDir != "" {
			entries, err := os.ReadDir(*fwDir)
			if err != nil {
				log.Fatal(err)
			}
			for _, e := range entries {
				if b, err := os.ReadFile(filepath.Join(*fwDir, e.Name())); err == nil && e.Type().IsRegular() {
					fs.Add(e.Name(), b)
					log.Printf("firmware /%s (%d bytes)", e.Name(), len(b))
				}
			}
		}
		if fwUDPEnabled {
			listen("fw coap", *fwCoap, fs.ListenUDP)
		}
		if fwDTLSEnabled {
			listen("fw coaps", *fwCoaps, func(a string) (net.Addr, error) {
				dc, err := cb.DTLSConfig(coap.CertificateModes{})
				if err != nil {
					return nil, err
				}
				return fs.ListenDTLS(a, dc.Options...)
			})
		}
	}

	var configs leshanapi.BootstrapStore = bootstrap.NewMemoryConfigStore()
	if durable, ok := devices.(*sqlite.Devices); ok {
		configs = durable.BootstrapConfigs()
	}
	if durable, ok := devices.(*postgresDevices); ok {
		configs = durable.BootstrapConfigs()
	}
	recordSession := apiv1.NewBootstrapSessionRecorder(sessions, "default")
	bs := bootstrap.New(bootstrap.Config{Configs: configs, MaxPendingHandshakes: *maxPendingHandshakes, OnSession: func(r bootstrap.Result) {
		if err := recordSession(r); err != nil {
			log.Printf("cannot record bootstrap session: %v", err)
		}
		if *verbose || r.Err != nil {
			log.Printf("bootstrap %s: steps=%v err=%v", r.Endpoint, r.Steps, r.Err)
		}
	}})
	listen("bs coap", *bsCoap, func(a string) (net.Addr, error) { return bs.ListenUDP(a) })
	listen("bs coaps", *bsCoaps, func(a string) (net.Addr, error) {
		return bs.ListenDTLS(a, bootstrap.DTLSConfig{CIDLength: *cidLen, DisableCID: *cidLen == 0})
	})

	probes := obs.New(nil, func() int { return len(srv.Store().All()) }, *metrics, &obs.Process)
	probes.SetAsyncStats(srv.AsyncStats)
	probes.SetQueueDepth(executor.QueueDepth)
	var servers []*http.Server
	serve := func(name, addr string, h http.Handler) {
		if addr == "" {
			return
		}
		// Request contexts derive from ctx, so open SSE streams end on a signal.
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			log.Fatalf("%s %s: %v", name, addr, err)
		}
		hs := &http.Server{Addr: addr, Handler: storeFailureHandler(h), ReadHeaderTimeout: 10 * time.Second,
			BaseContext: func(net.Listener) context.Context { return ctx }}
		servers = append(servers, hs)
		go func() {
			log.Printf("%s listening on %s%s", name, addr, *prefix)
			if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatalf("%s %s: %v", name, addr, err)
			}
		}()
	}
	serve("rest", *httpAddr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz", "/readyz", "/metrics":
			probes.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/v1" || strings.HasPrefix(r.URL.Path, "/v1/") {
			native.ServeHTTP(w, r)
			return
		}
		api.ServeHTTP(w, r)
	}))
	serve("bs rest", *bsHTTP, leshanapi.NewBootstrap(*prefix, configs, bs.Security()))
	probes.SetReady(true)

	<-ctx.Done()
	<-watermarkDone
	<-runnerDone
	<-recoveryDone
	probes.SetReady(false)
	log.Print("shutting down")
	for _, hs := range servers {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := hs.Shutdown(sctx); err != nil {
			_ = hs.Close()
		}
		cancel()
	}
	cleanShutdown := true
	if err := dispatcher.Close(); err != nil {
		cleanShutdown = false
		log.Print(err)
	}
	if err := executor.Close(); err != nil {
		cleanShutdown = false
		log.Print(err)
	}
	if err := bs.Close(); err != nil {
		cleanShutdown = false
		log.Print(err)
	}
	if err := cb.Close(); err != nil {
		cleanShutdown = false
		log.Print(err)
	}
	if err := srv.Close(); err != nil {
		cleanShutdown = false
		log.Print(err)
	}
	if run != nil && cleanShutdown {
		if err := run.CloseRunIfNoPending(context.Background()); err != nil {
			log.Printf("close receipt run: %v", err)
		}
	}
}

func logEvent(e server.Event) {
	switch e := e.(type) {
	case server.Registered:
		log.Printf("registered %s id=%s addr=%v lifetime=%v binding=%s queue=%v", e.Registration.Endpoint,
			e.Registration.ID, e.Registration.RemoteAddr(), e.Registration.Lifetime, e.Registration.Binding, e.Registration.QueueMode)
	case server.Updated:
		log.Printf("updated %s addr=%v lifetime=%v", e.Registration.Endpoint, e.Registration.RemoteAddr(), e.Registration.Lifetime)
	case server.Deregistered:
		log.Printf("deregistered %s: %s", e.Registration.Endpoint, e.Reason)
	case server.Notification:
		log.Printf("notify %s %v", e.Registration.Endpoint, e.Observation.Paths)
	case server.SendReceived:
		log.Printf("send %s %d nodes", e.Registration.Endpoint, len(e.Nodes))
	case server.Awake:
		log.Printf("awake %s", e.Registration.Endpoint)
	}
}

package apiv1

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

func (o Options) registration(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "GET, DELETE")
		WriteProblem(w, 405, "method_not_allowed", "Expected GET or DELETE")
		return
	}
	scope := "devices:read"
	if r.Method == http.MethodDelete {
		scope = "devices:write"
	}
	RequireScope(scope)(http.HandlerFunc(o.serveRegistration)).ServeHTTP(w, r)
}

func (o Options) serveRegistration(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSuffix(strings.TrimPrefix(r.URL.EscapedPath(), "/v1/devices/"), "/registration")
	ep, err := url.PathUnescape(raw)
	if err != nil || ep == "" || strings.Contains(raw, "/") {
		WriteProblem(w, 404, "not_found", "Unknown device path")
		return
	}
	tenant := TenantFrom(r.Context())
	if _, err := o.Devices.Get(tenant, ep); err != nil {
		if errors.Is(err, store.ErrDeviceNotFound) {
			WriteProblem(w, 404, "not_found", "Device not found")
		} else {
			WriteProblem(w, 500, "internal_error", "Cannot get device")
		}
		return
	}
	notRegistered := func() { WriteProblem(w, 404, "not_registered", "Device is not registered") }
	if o.Server == nil || tenant != o.ServerTenant {
		notRegistered()
		return
	}
	reg, ok, err := server.Checked(o.Server.Store()).ByEndpointChecked(ep)
	if err != nil {
		WriteProblem(w, 500, "internal_error", "Cannot get registration")
		return
	}
	if !ok || reg.Expired(time.Now()) {
		notRegistered()
		return
	}
	if r.Method == http.MethodDelete {
		removed, err := o.Server.RemoveRegistrationChecked(ep)
		if err != nil {
			WriteProblem(w, 500, "internal_error", "Cannot remove registration")
			return
		}
		if !removed {
			notRegistered()
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	deviceJSON(w, http.StatusOK, registrationView(reg, o.Server.Awake(ep)))
}

// RegistrationView projects a session into the native API registration schema.
// The caller supplies reachability at the time of the snapshot.
func RegistrationView(r *server.Registration, awake bool) map[string]any {
	return registrationView(r, awake)
}

// contentFormatName returns the native API name of f, or "" when it has none.
func contentFormatName(f lwm2m.ContentFormat) string {
	switch f.Canonical() {
	case lwm2m.FormatText:
		return "text"
	case lwm2m.FormatLinkFormat:
		return "link-format"
	case lwm2m.FormatOpaque:
		return "opaque"
	case lwm2m.FormatCBOR:
		return "cbor"
	case lwm2m.FormatSenMLJSON:
		return "senml-json"
	case lwm2m.FormatSenMLCBOR:
		return "senml-cbor"
	case lwm2m.FormatSenMLETCHJSON:
		return "senml-etch-json"
	case lwm2m.FormatSenMLETCHCBOR:
		return "senml-etch-cbor"
	case lwm2m.FormatTLV:
		return "tlv"
	case lwm2m.FormatOMAJSON:
		return "oma-json"
	case lwm2m.FormatLwM2MCBOR:
		return "lwm2m-cbor"
	}
	return ""
}

// registrationTransport prefers the live session over the registered binding.
func registrationTransport(r *server.Registration) string {
	if p := r.Peer(); p != nil {
		return p.Binding()
	}
	return strings.TrimSuffix(r.Binding, "Q")
}

// registrationView is shared by device summaries and the current-session resource.
// AppendRegistrationView encodes the same fields for events; keep them in step.
func registrationView(r *server.Registration, awake bool) map[string]any {
	objects := make([]map[string]any, 0, len(r.Objects))
	for _, obj := range r.Objects {
		instances := obj.Instances
		if instances == nil {
			instances = []uint16{}
		}
		entry := map[string]any{"id": obj.ID, "instances": instances}
		if obj.Version != "" {
			entry["version"] = obj.Version
		}
		objects = append(objects, entry)
	}
	formats := make([]string, 0, len(r.ContentFormats))
	for _, f := range r.ContentFormats {
		if name := contentFormatName(f); name != "" {
			formats = append(formats, name)
		}
	}
	reg := map[string]any{"lifetimeSeconds": int64(r.Lifetime / time.Second), "queueMode": r.QueueMode, "rootPath": r.RootPath, "objects": objects, "contentFormats": formats, "awake": awake}
	for key, value := range map[string]string{"id": r.ID, "lwm2mVersion": r.Version, "binding": r.Binding, "sms": r.SMS, "transport": registrationTransport(r)} {
		if value != "" {
			reg[key] = value
		}
	}
	if r.ProfileIDs != nil {
		reg["profileIds"] = r.ProfileIDs
	}
	if a := r.RemoteAddr(); a != nil && a.String() != "" {
		reg["address"] = a.String()
	}
	identity := map[string]any{}
	switch r.Identity.Mode {
	case server.ModeBroker:
		identity["mode"] = "broker"
	case server.ModeOSCORE:
		identity["mode"] = "oscore"
		identity["oscoreSenderId"] = base64.StdEncoding.EncodeToString(r.Identity.OSCORESenderID)
	case server.ModeNoSec:
		identity["mode"] = "none"
	case server.ModePSK:
		identity["mode"] = "psk"
		if r.Identity.PSKIdentity != "" {
			identity["pskIdentity"] = r.Identity.PSKIdentity
		}
	case server.ModeRPK:
		identity["mode"] = "rpk"
		if len(r.Identity.PublicKey) > 0 {
			identity["publicKey"] = r.Identity.PublicKey
		}
	case server.ModeX509:
		identity["mode"] = "x509"
		if r.Identity.CertCN != "" {
			identity["certificateSubject"] = r.Identity.CertCN
		}
	}
	if len(identity) > 0 {
		reg["identity"] = identity
	}
	if !r.RegisteredAt.IsZero() {
		reg["registeredAt"] = r.RegisteredAt.UTC()
	}
	if !r.LastUpdate.IsZero() {
		reg["lastUpdateAt"] = r.LastUpdate.UTC()
		if r.Lifetime > 0 {
			reg["expiresAt"] = r.LastUpdate.Add(r.Lifetime).UTC()
		}
	}
	return reg
}

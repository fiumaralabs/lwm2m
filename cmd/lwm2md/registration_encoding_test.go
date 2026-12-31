package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"math/rand/v2"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// legacyRegistrationView and legacyRegistrationEvent are the map+json.Marshal
// encoder that registrationEvent replaced. They are a frozen copy, independent of
// apiv1.RegistrationView, so they stay a valid reference for the event bytes.
func legacyRegistrationView(r *server.Registration, awake bool) map[string]any {
	if r == nil {
		return nil
	}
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
		name := map[string]string{"text/plain": "text", "application/link-format": "link-format", "application/octet-stream": "opaque", "application/cbor": "cbor", "application/senml+json": "senml-json", "application/senml+cbor": "senml-cbor", "application/senml-etch+json": "senml-etch-json", "application/senml-etch+cbor": "senml-etch-cbor", "application/vnd.oma.lwm2m+tlv": "tlv", "application/vnd.oma.lwm2m+json": "oma-json", "application/vnd.oma.lwm2m+cbor": "lwm2m-cbor"}[f.Canonical().String()]
		if name != "" {
			formats = append(formats, name)
		}
	}
	reg := map[string]any{"lifetimeSeconds": int64(r.Lifetime / time.Second), "queueMode": r.QueueMode, "rootPath": r.RootPath, "objects": objects, "contentFormats": formats, "awake": awake}
	transport := strings.TrimSuffix(r.Binding, "Q")
	if p := r.Peer(); p != nil {
		transport = p.Binding()
	}
	for key, value := range map[string]string{"id": r.ID, "lwm2mVersion": r.Version, "binding": r.Binding, "sms": r.SMS, "transport": transport} {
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

var changedKeys = []string{"lwm2mVersion", "lifetimeSeconds", "binding", "queueMode", "sms", "profileIds", "rootPath", "objects", "contentFormats", "identity", "transport", "address"}

func legacyRegistrationEvent(events store.Events, e server.Event) {
	var r *server.Registration
	var kind string
	var data map[string]any
	switch e := e.(type) {
	case server.Registered:
		r, kind = e.Registration, "created"
		data = map[string]any{"registration": legacyRegistrationView(r, true), "replaced": legacyRegistrationView(e.Replaced, false)}
	case server.Updated:
		r, kind = e.Registration, "updated"
		current, previous := legacyRegistrationView(r, true), legacyRegistrationView(&e.Previous, true)
		changed := []string{}
		for _, key := range changedKeys {
			if !reflect.DeepEqual(current[key], previous[key]) {
				changed = append(changed, key)
			}
		}
		data = map[string]any{"registration": current, "changed": changed}
	case server.Deregistered:
		r, kind = e.Registration, "deleted"
		data = map[string]any{"registration": legacyRegistrationView(r, false), "reason": e.Reason.String()}
	default:
		return
	}
	if body, err := json.Marshal(data); err == nil {
		_, _ = events.Append("default", "lwm2m.registration."+kind, r.Endpoint, body)
	}
}

// lastEvent keeps the last appended event without allocating, so allocation
// counts cover the encoder only.
type lastEvent struct {
	store.Events
	n            int
	kind, device string
	data         []byte
}

func (l *lastEvent) Append(_, kind, device string, data json.RawMessage) (store.Event, error) {
	l.n, l.kind, l.device, l.data = l.n+1, kind, device, data
	return store.Event{}, nil
}

// checkEncoding compares an event with the legacy encoder and returns its bytes,
// or nil when neither encoder can represent the registration.
func checkEncoding(t *testing.T, e server.Event) []byte {
	t.Helper()
	var got, want lastEvent
	registrationEvent(&got, e)
	legacyRegistrationEvent(&want, e)
	if got.n != want.n || got.kind != want.kind || got.device != want.device || !bytes.Equal(got.data, want.data) {
		t.Fatalf("%T differs\n got %d %s %q %s\nwant %d %s %q %s", e, got.n, got.kind, got.device, got.data, want.n, want.kind, want.device, want.data)
	}
	return got.data
}

func encodingRegistration() *server.Registration {
	now := time.Date(2026, 12, 30, 18, 30, 0, 123456789, time.FixedZone("CET", 3600))
	return &server.Registration{ID: "abcdefghijklmnop", Endpoint: "dev-000001", Version: "1.1", Lifetime: time.Hour, Binding: "U",
		Identity: server.Identity{Mode: server.ModeNoSec, Addr: "127.0.0.1:12345"}, Addr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345},
		RegisteredAt: now, LastUpdate: now, ContentFormats: []lwm2m.ContentFormat{110, 112, 11542},
		Objects: []link.Object{{ID: 1, Version: "1.1", Instances: []uint16{0}}, {ID: 3, Version: "1.1", Instances: []uint16{0}}, {ID: 4, Version: "1.2", Instances: []uint16{0}}, {ID: 5, Instances: []uint16{0}}, {ID: 3303, Version: "1.1", Instances: []uint16{0, 1}}}}
}

type textAddr string

func (textAddr) Network() string  { return "test" }
func (a textAddr) String() string { return string(a) }

func TestRegistrationEventEncoding(t *testing.T) {
	const nasty = "é\"\\<>&\u2028\u2029\x00\x1f\x7f\b\f\n\r\t\xff😀"
	type reg = server.Registration
	identity := func(id server.Identity) func(*reg) { return func(r *reg) { r.Identity = id } }
	addr := func(a net.Addr) func(*reg) { return func(r *reg) { r.Addr = a } }
	covered := map[string]bool{}
	for name, tc := range map[string]struct {
		edit    func(*reg)
		changed string // expected JSON when edit turns the base registration into the current one
	}{
		"same":               {func(*reg) {}, `[]`},
		"version":            {func(r *reg) { r.Version = "1.2" }, `["lwm2mVersion"]`},
		"no version":         {func(r *reg) { r.Version = "" }, `["lwm2mVersion"]`},
		"lifetime":           {func(r *reg) { r.Lifetime = time.Minute }, `["lifetimeSeconds"]`},
		"infinite lifetime":  {func(r *reg) { r.Lifetime = 0 }, `["lifetimeSeconds"]`},
		"negative lifetime":  {func(r *reg) { r.Lifetime = -1500 * time.Millisecond }, `["lifetimeSeconds"]`},
		"sub-second":         {func(r *reg) { r.Lifetime += time.Millisecond }, `[]`},
		"binding":            {func(r *reg) { r.Binding = "UQ" }, `["binding"]`},
		"binding, transport": {func(r *reg) { r.Binding = "T" }, `["binding","transport"]`},
		"no binding":         {func(r *reg) { r.Binding = "" }, `["binding","transport"]`},
		"queue mode":         {func(r *reg) { r.QueueMode = true }, `["queueMode"]`},
		"sms":                {func(r *reg) { r.SMS = nasty }, `["sms"]`},
		"profiles":           {func(r *reg) { r.ProfileIDs = []string{"oma:1", nasty, ""} }, `["profileIds"]`},
		"empty profiles":     {func(r *reg) { r.ProfileIDs = []string{} }, `["profileIds"]`},
		"root path":          {func(r *reg) { r.RootPath = "/lwm2m" + nasty }, `["rootPath"]`},
		"no objects":         {func(r *reg) { r.Objects = nil }, `["objects"]`},
		"object id":          {func(r *reg) { r.Objects[0].ID = 65535 }, `["objects"]`},
		"object version":     {func(r *reg) { r.Objects[0].Version = nasty }, `["objects"]`},
		"object instances":   {func(r *reg) { r.Objects[0].Instances = []uint16{0, 65535} }, `["objects"]`},
		"nil instances":      {func(r *reg) { r.Objects[0].Instances = nil }, `["objects"]`},
		"object order":       {func(r *reg) { r.Objects[0], r.Objects[1] = r.Objects[1], r.Objects[0] }, `["objects"]`},
		"no formats":         {func(r *reg) { r.ContentFormats = nil }, `["contentFormats"]`},
		"formats":            {func(r *reg) { r.ContentFormats = []lwm2m.ContentFormat{0, 40, 42, 50, 60, 320, 322, 11543, 11544} }, `["contentFormats"]`},
		"format alias":       {func(r *reg) { r.ContentFormats = []lwm2m.ContentFormat{110, 112, 1542} }, `[]`},
		"unknown format":     {func(r *reg) { r.ContentFormats = []lwm2m.ContentFormat{9, 110, 112, 999, 11542, 10} }, `[]`},
		"nosec address":      {identity(server.Identity{Addr: "127.0.0.1:2"}), `[]`},
		"psk":                {identity(server.Identity{Mode: server.ModePSK, PSKIdentity: nasty}), `["identity"]`},
		"psk empty":          {identity(server.Identity{Mode: server.ModePSK}), `["identity"]`},
		"rpk":                {identity(server.Identity{Mode: server.ModeRPK, PublicKey: []byte{0xfb, 0xff, 1, 2}}), `["identity"]`},
		"rpk empty":          {identity(server.Identity{Mode: server.ModeRPK, PublicKey: []byte{}}), `["identity"]`},
		"x509":               {identity(server.Identity{Mode: server.ModeX509, CertCN: nasty}), `["identity"]`},
		"x509 empty":         {identity(server.Identity{Mode: server.ModeX509}), `["identity"]`},
		"oscore":             {identity(server.Identity{Mode: server.ModeOSCORE, OSCORESenderID: []byte{0xfb, 0xff}, OSCOREIDContext: []byte{1}}), `["identity"]`},
		"oscore empty":       {identity(server.Identity{Mode: server.ModeOSCORE}), `["identity"]`},
		"broker":             {identity(server.Identity{Mode: server.ModeBroker, BrokerPrincipal: "p"}), `["identity"]`},
		"unknown mode":       {identity(server.Identity{Mode: 99}), `["identity"]`},
		"port":               {addr(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}), `["address"]`},
		"4-byte ip":          {addr(&net.UDPAddr{IP: net.IP{127, 0, 0, 1}, Port: 12345}), `[]`},
		"ipv6 zone":          {addr(&net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: 5, Zone: "en<0>"}), `["address"]`},
		"tcp same text":      {addr(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}), `[]`},
		"no ip":              {addr(&net.UDPAddr{}), `["address"]`},
		"typed nil address":  {addr((*net.UDPAddr)(nil)), `["address"]`},
		"text address":       {addr(textAddr(nasty)), `["address"]`},
		"empty address":      {addr(textAddr("")), `["address"]`},
		"nil address":        {addr(nil), `["address"]`},
		"no id, no times":    {func(r *reg) { r.ID, r.RegisteredAt, r.LastUpdate = "", time.Time{}, time.Time{} }, `[]`},
		"year 10000":         {func(r *reg) { r.LastUpdate = time.Date(9999, 12, 31, 23, 59, 0, 0, time.UTC) }, ``},
		"zero registration":  {func(r *reg) { *r = reg{} }, `["lwm2mVersion","lifetimeSeconds","binding","objects","contentFormats","transport","address"]`},
	} {
		t.Run(name, func(t *testing.T) {
			base, edited := encodingRegistration(), encodingRegistration()
			tc.edit(edited)
			body := checkEncoding(t, server.Updated{Registration: edited, Previous: *base})
			if tc.changed == "" {
				if body != nil {
					t.Fatalf("unrepresentable time was encoded: %s", body)
				}
			} else if !bytes.HasPrefix(body, []byte(`{"changed":`+tc.changed+`,"registration":{`)) {
				t.Fatalf("changed: got %s, want %s", body, tc.changed)
			}
			for _, key := range changedKeys {
				if strings.Contains(tc.changed, `"`+key+`"`) {
					covered[key] = true
				}
			}
			checkEncoding(t, server.Updated{Registration: base, Previous: *edited})
			checkEncoding(t, server.Updated{Registration: edited, Previous: *edited})
			checkEncoding(t, server.Registered{Registration: edited})
			checkEncoding(t, server.Registered{Registration: edited, Replaced: base})
			checkEncoding(t, server.Registered{Registration: base, Replaced: edited})
			for reason := server.ReasonDeregistered; reason <= server.ReasonRemoved; reason++ {
				checkEncoding(t, server.Deregistered{Registration: edited, Reason: reason})
			}
		})
	}
	for _, key := range changedKeys {
		if !covered[key] {
			t.Errorf("no case changes %s", key)
		}
	}
	checkEncoding(t, server.Notification{})
	// Each byte alone, so that no other character forces escaping.
	for c := range 256 {
		r := encodingRegistration()
		r.SMS = "a" + string([]byte{byte(c)}) + "b"
		checkEncoding(t, server.Registered{Registration: r})
	}
}

// randomRegistration draws every field from small pools, so that two draws often agree.
func randomRegistration(rnd *rand.Rand, text string, raw []byte) *server.Registration {
	str := func() string {
		pool := []string{"", "a", "1.1", "UQ", "é😀", `"\`, "<>&", "\u2028\x00\xff", text}
		return pool[rnd.IntN(len(pool))]
	}
	blob := func() []byte { return [][]byte{nil, {}, {0xfb, 0xff}, raw}[rnd.IntN(4)] }
	when := func() time.Time {
		switch rnd.IntN(20) {
		case 0:
			return time.Date(9999, 12, 31, 23, 0, 0, 0, time.UTC)
		case 1:
			return time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC)
		case 2, 3, 4:
			return time.Time{}
		}
		return time.Unix(rnd.Int64N(1<<33), rnd.Int64N(1e9)).In(time.FixedZone("x", 5400))
	}
	r := &server.Registration{ID: str(), Endpoint: str(), Version: str(), Binding: str(), SMS: str(), RootPath: str(), QueueMode: rnd.IntN(2) == 0,
		Lifetime:     []time.Duration{0, -time.Second, time.Hour, time.Hour + 1, time.Duration(rnd.Int64())}[rnd.IntN(5)],
		RegisteredAt: when(), LastUpdate: when(),
		Identity: server.Identity{Mode: server.SecurityMode(rnd.IntN(8)), PSKIdentity: str(), CertCN: str(), Addr: str(), PublicKey: blob(), OSCORESenderID: blob(), OSCOREIDContext: blob()},
		Addr:     []net.Addr{nil, textAddr(str()), (*net.UDPAddr)(nil), &net.UDPAddr{IP: blob(), Port: rnd.IntN(3), Zone: str()}, &net.UDPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 5683}, &net.TCPAddr{IP: net.IP{10, 0, 0, 1}, Port: 5683}}[rnd.IntN(6)]}
	if rnd.IntN(2) == 0 {
		r.ProfileIDs = []string{}
		for range rnd.IntN(3) {
			r.ProfileIDs = append(r.ProfileIDs, str())
		}
	}
	for range rnd.IntN(3) {
		o := link.Object{ID: uint16(rnd.IntN(2)), Version: str()}
		for range rnd.IntN(3) {
			o.Instances = append(o.Instances, uint16(rnd.Uint32()))
		}
		r.Objects = append(r.Objects, o)
	}
	formats := []lwm2m.ContentFormat{0, 1541, 50, 11543, 1543, 11542, 1542, 110, 9, lwm2m.ContentFormat(rnd.Uint32())}
	for range rnd.IntN(3) {
		r.ContentFormats = append(r.ContentFormats, formats[rnd.IntN(len(formats))])
	}
	return r
}

func checkRandomEncoding(t *testing.T, seed uint64, text string, raw []byte) (encoded bool) {
	t.Helper()
	rnd := rand.New(rand.NewPCG(seed, 974))
	a, b := randomRegistration(rnd, text, raw), randomRegistration(rnd, text, raw)
	encoded = checkEncoding(t, server.Updated{Registration: a, Previous: *b}) != nil
	checkEncoding(t, server.Registered{Registration: a})
	checkEncoding(t, server.Registered{Registration: a, Replaced: b})
	checkEncoding(t, server.Deregistered{Registration: a, Reason: server.DeregisterReason(rnd.IntN(4))})
	return encoded
}

func TestRegistrationEventEncodingRandom(t *testing.T) {
	encoded := 0
	for seed := range uint64(5000) {
		if checkRandomEncoding(t, seed, "urn:dev:<1>", []byte{1, 2, 3, 4}) {
			encoded++
		}
	}
	if encoded < 2500 || encoded == 5000 {
		t.Fatalf("%d of 5000 random registrations were representable; want most but not all", encoded)
	}
}

func FuzzRegistrationEventEncoding(f *testing.F) {
	f.Add(uint64(1), "é\"<>&\u2028\xff", []byte{127, 0, 0, 1})
	f.Fuzz(func(t *testing.T, seed uint64, text string, raw []byte) { checkRandomEncoding(t, seed, text, raw) })
}

type encodingPeer struct {
	binding string
	addr    net.Addr
}

func (*encodingPeer) Exchange(context.Context, *server.Message) (*server.Message, error) {
	return nil, context.Canceled
}
func (*encodingPeer) Identity() server.Identity {
	return server.Identity{Mode: server.ModeBroker, BrokerPrincipal: "live"}
}
func (p *encodingPeer) RemoteAddr() net.Addr { return p.addr }
func (p *encodingPeer) Binding() string      { return p.binding }

// A live session supplies the transport and address instead of the stored fields.
func TestRegistrationEventEncodingLivePeer(t *testing.T) {
	var bodies []string
	srv := server.New(server.Config{OnEvent: func(e server.Event) { bodies = append(bodies, string(checkEncoding(t, e))) }})
	defer srv.Close()
	send := func(peer server.Peer, m *server.Message) *server.Message {
		resp, after := srv.HandleUplink(peer, m)
		if after != nil {
			after()
		}
		if resp == nil || resp.Code>>5 != 2 {
			t.Fatalf("%s: %+v", m.Path, resp)
		}
		return resp
	}
	first := &encodingPeer{"U", &net.UDPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 5683}}
	second := &encodingPeer{"T", &net.TCPAddr{IP: net.IPv4(10, 0, 0, 2), Port: 5683}}
	register := &server.Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=live", "lt=60", "lwm2m=1.1"}, Payload: []byte("</1/0>,</3/0>")}
	send(first, register)
	resp := send(first, register)
	path := "/" + strings.Join(resp.Location, "/")
	send(second, &server.Message{Code: codes.POST, Path: path})
	send(second, &server.Message{Code: codes.DELETE, Path: path})
	all := strings.Join(bodies, "\n")
	for _, want := range []string{`"replaced":null`, `"replaced":{"address":"10.0.0.1:5683"`, `{"changed":["transport","address"],"registration":{"address":"10.0.0.2:5683"`, `"transport":"T"`, `{"reason":"deregistered"`} {
		if !strings.Contains(all, want) {
			t.Errorf("no event contains %s in\n%s", want, all)
		}
	}
}

func encodingEvents() map[string]server.Event {
	r, moved := encodingRegistration(), encodingRegistration()
	moved.Addr = &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 23456}
	return map[string]server.Event{
		"created":  server.Registered{Registration: r},
		"replaced": server.Registered{Registration: r, Replaced: moved},
		"updated":  server.Updated{Registration: r, Previous: *encodingRegistration()},
		"moved":    server.Updated{Registration: r, Previous: *moved},
		"deleted":  server.Deregistered{Registration: r},
	}
}

func TestRegistrationEventAllocations(t *testing.T) {
	for name, e := range encodingEvents() {
		var events lastEvent
		if n := testing.AllocsPerRun(200, func() { registrationEvent(&events, e) }); n > 10 {
			t.Errorf("%s: %v allocations per event, want at most 10", name, n)
		} else {
			t.Logf("%s: %v allocations, %d bytes", name, n, len(events.data))
		}
	}
}

func BenchmarkRegistrationEvent(b *testing.B) {
	for name, e := range encodingEvents() {
		for encoder, encode := range map[string]func(store.Events, server.Event){"map": legacyRegistrationEvent, "append": registrationEvent} {
			b.Run(name+"/"+encoder, func(b *testing.B) {
				b.ReportAllocs()
				var events lastEvent
				for b.Loop() {
					encode(&events, e)
				}
			})
		}
	}
}

package apiv1

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
)

// AppendRegistrationView appends the JSON encoding of RegistrationView(r, awake),
// byte for byte what json.Marshal returns for it, or null for a nil r. Like
// json.Marshal it fails on a time outside years 0 to 9999.
func AppendRegistrationView(b []byte, r *server.Registration, awake bool) ([]byte, error) {
	if r == nil {
		return append(b, "null"...), nil
	}
	return appendRegistration(b, r, awake, registrationAddress(r))
}

// AppendRegistrationUpdate appends {"changed":[...],"registration":{...}}, where
// changed names the fields that differ between the views of previous and current.
func AppendRegistrationUpdate(b []byte, current, previous *server.Registration) ([]byte, error) {
	// A live session's address can move at any time: read it once, so that
	// changed and registration agree.
	address := registrationAddress(current)
	b = appendChanged(append(b, `{"changed":`...), current, previous, address)
	b, err := appendRegistration(append(b, `,"registration":`...), current, true, address)
	return append(b, '}'), err
}

func registrationAddress(r *server.Registration) string {
	if a := r.RemoteAddr(); a != nil {
		return a.String()
	}
	return ""
}

// appendRegistration writes the keys in sorted order, as json.Marshal does for a map.
func appendRegistration(b []byte, r *server.Registration, awake bool, address string) ([]byte, error) {
	b = append(b, '{')
	if address != "" {
		b = append(appendString(append(b, `"address":`...), address), ',')
	}
	b = strconv.AppendBool(append(b, `"awake":`...), awake)
	b = appendField(b, `,"binding":`, r.Binding)
	b = append(b, `,"contentFormats":[`...)
	first := true
	for _, f := range r.ContentFormats {
		if name := contentFormatName(f); name != "" {
			b, first = appendComma(b, first), false
			b = appendString(b, name)
		}
	}
	b = append(b, ']')
	var expires time.Time
	if !r.LastUpdate.IsZero() && r.Lifetime > 0 {
		expires = r.LastUpdate.Add(r.Lifetime)
	}
	b, expiresErr := appendTime(b, `,"expiresAt":"`, expires)
	b = appendField(b, `,"id":`, r.ID)
	switch id := r.Identity; id.Mode {
	case server.ModeBroker:
		b = append(b, `,"identity":{"mode":"broker"}`...)
	case server.ModeOSCORE:
		b = append(b, `,"identity":{"mode":"oscore","oscoreSenderId":"`...)
		b = append(base64.StdEncoding.AppendEncode(b, id.OSCORESenderID), `"}`...)
	case server.ModeNoSec:
		b = append(b, `,"identity":{"mode":"none"}`...)
	case server.ModePSK:
		b = append(b, `,"identity":{"mode":"psk"`...)
		b = append(appendField(b, `,"pskIdentity":`, id.PSKIdentity), '}')
	case server.ModeRPK:
		b = append(b, `,"identity":{"mode":"rpk"`...)
		if len(id.PublicKey) > 0 {
			b = append(base64.StdEncoding.AppendEncode(append(b, `,"publicKey":"`...), id.PublicKey), '"')
		}
		b = append(b, '}')
	case server.ModeX509:
		b = append(b, `,"identity":{`...)
		if id.CertCN != "" {
			b = append(appendString(append(b, `"certificateSubject":`...), id.CertCN), ',')
		}
		b = append(b, `"mode":"x509"}`...)
	}
	b, updateErr := appendTime(b, `,"lastUpdateAt":"`, r.LastUpdate)
	b = strconv.AppendInt(append(b, `,"lifetimeSeconds":`...), int64(r.Lifetime/time.Second), 10)
	b = appendField(b, `,"lwm2mVersion":`, r.Version)
	b = append(b, `,"objects":[`...)
	for i, obj := range r.Objects {
		b = strconv.AppendUint(append(appendComma(b, i == 0), `{"id":`...), uint64(obj.ID), 10)
		b = append(b, `,"instances":[`...)
		for j, instance := range obj.Instances {
			b = strconv.AppendUint(appendComma(b, j == 0), uint64(instance), 10)
		}
		b = append(appendField(append(b, ']'), `,"version":`, obj.Version), '}')
	}
	b = append(b, ']')
	if r.ProfileIDs != nil {
		b = append(b, `,"profileIds":[`...)
		for i, id := range r.ProfileIDs {
			b = appendString(appendComma(b, i == 0), id)
		}
		b = append(b, ']')
	}
	b = strconv.AppendBool(append(b, `,"queueMode":`...), r.QueueMode)
	b, registeredErr := appendTime(b, `,"registeredAt":"`, r.RegisteredAt)
	b = appendString(append(b, `,"rootPath":`...), r.RootPath)
	b = appendField(b, `,"sms":`, r.SMS)
	b = appendField(b, `,"transport":`, registrationTransport(r))
	return append(b, '}'), errors.Join(expiresErr, updateErr, registeredErr)
}

// appendChanged compares what the views show, not the raw fields: for example a
// NoSec identity shows no address, and unnamed content formats are left out.
func appendChanged(b []byte, c, p *server.Registration, address string) []byte {
	b = append(b, '[')
	first := true
	for _, field := range [...]struct {
		name string
		same bool
	}{
		{"lwm2mVersion", c.Version == p.Version},
		{"lifetimeSeconds", c.Lifetime/time.Second == p.Lifetime/time.Second},
		{"binding", c.Binding == p.Binding},
		{"queueMode", c.QueueMode == p.QueueMode},
		{"sms", c.SMS == p.SMS},
		{"profileIds", (c.ProfileIDs == nil) == (p.ProfileIDs == nil) && slices.Equal(c.ProfileIDs, p.ProfileIDs)},
		{"rootPath", c.RootPath == p.RootPath},
		{"objects", slices.EqualFunc(c.Objects, p.Objects, sameObject)},
		{"contentFormats", sameContentFormats(c.ContentFormats, p.ContentFormats)},
		{"identity", sameIdentityView(&c.Identity, &p.Identity)},
		{"transport", registrationTransport(c) == registrationTransport(p)},
		{"address", address == registrationAddress(p)},
	} {
		if !field.same {
			b, first = appendComma(b, first), false
			b = appendString(b, field.name)
		}
	}
	return append(b, ']')
}

func sameObject(a, b link.Object) bool {
	return a.ID == b.ID && a.Version == b.Version && slices.Equal(a.Instances, b.Instances)
}

func sameContentFormats(a, b []lwm2m.ContentFormat) bool {
	for {
		var x, y string
		x, a = nextContentFormat(a)
		y, b = nextContentFormat(b)
		if x != y {
			return false
		}
		if x == "" {
			return true
		}
	}
}

// nextContentFormat returns the first named format and what follows it, or "".
func nextContentFormat(formats []lwm2m.ContentFormat) (string, []lwm2m.ContentFormat) {
	for i, f := range formats {
		if name := contentFormatName(f); name != "" {
			return name, formats[i+1:]
		}
	}
	return "", nil
}

func sameIdentityView(a, b *server.Identity) bool {
	if a.Mode != b.Mode {
		return a.Mode > server.ModeBroker && b.Mode > server.ModeBroker // unknown modes show no identity
	}
	switch a.Mode {
	case server.ModeOSCORE:
		return bytes.Equal(a.OSCORESenderID, b.OSCORESenderID)
	case server.ModePSK:
		return a.PSKIdentity == b.PSKIdentity
	case server.ModeRPK:
		return bytes.Equal(a.PublicKey, b.PublicKey)
	case server.ModeX509:
		return a.CertCN == b.CertCN
	}
	return true
}

func appendComma(b []byte, first bool) []byte {
	if first {
		return b
	}
	return append(b, ',')
}

// appendField appends key and the string s, or nothing when s is empty.
func appendField(b []byte, key, s string) []byte {
	if s == "" {
		return b
	}
	return appendString(append(b, key...), s)
}

// appendTime appends key, which includes the opening quote, and t in UTC, or
// nothing when t is zero.
func appendTime(b []byte, key string, t time.Time) ([]byte, error) {
	if t.IsZero() {
		return b, nil
	}
	b, err := t.UTC().AppendText(append(b, key...))
	return append(b, '"'), err
}

// appendString leaves anything that may need escaping to encoding/json.
func appendString(b []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			quoted, _ := json.Marshal(s) // a string always encodes
			return append(b, quoted...)
		}
	}
	return append(append(append(b, '"'), s...), '"')
}

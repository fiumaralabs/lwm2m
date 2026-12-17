package bootstrap

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
)

// SecurityMode is /0/x/2 Security Mode (Core E.1).
type SecurityMode uint8

// SMSSecurityMode is the integer value of Security resource 6.
type SMSSecurityMode uint8

var smsModeNames = map[string]SMSSecurityMode{"RESERVED": 0, "SPS_DEVICE": 1, "SPS_SMARTCARD": 2, "NO_SEC": 3, "PROPRIETARY": 255}

func (m SMSSecurityMode) MarshalJSON() ([]byte, error) {
	for name, value := range smsModeNames {
		if m == value {
			return json.Marshal(name)
		}
	}
	return json.Marshal(uint8(m))
}

func (m *SMSSecurityMode) UnmarshalJSON(b []byte) error {
	var name string
	if json.Unmarshal(b, &name) == nil {
		value, ok := smsModeNames[name]
		if !ok {
			return fmt.Errorf("bootstrap: unknown SMS security mode %q", name)
		}
		*m = value
		return nil
	}
	var value uint8
	if err := json.Unmarshal(b, &value); err != nil {
		return err
	}
	*m = SMSSecurityMode(value)
	return nil
}

const (
	ModePSK   SecurityMode = 0
	ModeRPK   SecurityMode = 1
	ModeX509  SecurityMode = 2
	ModeNoSec SecurityMode = 3
	ModeEST   SecurityMode = 4
)

var modeNames = [...]string{"PSK", "RPK", "X509", "NO_SEC", "EST"}

// MarshalJSON writes the Leshan enum name ("PSK", "NO_SEC", ...).
func (m SecurityMode) MarshalJSON() ([]byte, error) {
	if int(m) >= len(modeNames) {
		return nil, fmt.Errorf("bootstrap: security mode %d", m)
	}
	return json.Marshal(modeNames[m])
}

// UnmarshalJSON reads the Leshan enum name or the resource value.
func (m *SecurityMode) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		for i, n := range modeNames {
			if n == s {
				*m = SecurityMode(i)
				return nil
			}
		}
		return fmt.Errorf("bootstrap: unknown security mode %q", s)
	}
	var n uint8
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*m = SecurityMode(n)
	return nil
}

// Bytes is an opaque value. Its JSON form is an array of byte values, as
// the Leshan bootstrap REST API sends it (zephyr-interop §4.3); signed
// Java bytes (-128..-1) are accepted too.
type Bytes []byte

func (b Bytes) MarshalJSON() ([]byte, error) {
	ints := make([]int, len(b))
	for i, c := range b {
		ints[i] = int(c)
	}
	return json.Marshal(ints)
}

func (b *Bytes) UnmarshalJSON(d []byte) error {
	var ints []int
	if err := json.Unmarshal(d, &ints); err != nil {
		return err
	}
	out := make(Bytes, len(ints))
	for i, v := range ints {
		if v < -128 || v > 255 {
			return fmt.Errorf("bootstrap: byte value %d out of range", v)
		}
		out[i] = byte(v)
	}
	*b = out
	return nil
}

// SecurityConfig is one /0 instance (Core E.1). Field names follow Leshan's
// BootstrapConfig.ServerSecurity so the bootstrap REST body maps 1:1.
type SecurityConfig struct {
	URI                     string           `json:"uri"`                           // res 0
	BootstrapServer         bool             `json:"bootstrapServer"`               // res 1
	SecurityMode            SecurityMode     `json:"securityMode"`                  // res 2
	PublicKeyOrID           Bytes            `json:"publicKeyOrId,omitempty"`       // res 3
	ServerPublicKey         Bytes            `json:"serverPublicKey,omitempty"`     // res 4
	SecretKey               Bytes            `json:"secretKey,omitempty"`           // res 5
	SMSSecurityMode         *SMSSecurityMode `json:"smsSecurityMode,omitempty"`     // res 6
	SMSBindingKeyParameters Bytes            `json:"smsBindingKeyParam,omitempty"`  // res 7
	SMSBindingSecretKeys    Bytes            `json:"smsBindingKeySecret,omitempty"` // res 8
	SMSServerNumber         *string          `json:"serverSmsNumber,omitempty"`     // res 9
	ServerID                *uint16          `json:"serverId,omitempty"`            // res 10
	// ClientOldOffTime is res 11, BootstrapServerAccountTimeout res 12
	// (BS-19: 0 = keep the account forever).
	ClientOldOffTime              *uint32  `json:"clientOldOffTime,omitempty"`
	BootstrapServerAccountTimeout *uint32  `json:"bootstrapServerAccountTimeout,omitempty"`
	MatchingType                  *uint32  `json:"matchingType,omitempty"`     // res 13
	SNI                           string   `json:"sni,omitempty"`              // res 14
	CertificateUsage              *uint32  `json:"certificateUsage,omitempty"` // res 15
	DTLSTLSCiphersuite            []uint32 `json:"cipherSuite,omitempty"`      // res 16
	// OSCORE is the /21 instance res 17 links to (Leshan "oscoreSecurityMode").
	OSCORE *uint16 `json:"oscoreSecurityMode,omitempty"`
}

// ServerConfig is one /1 instance (Core E.2), Leshan's ServerConfig.
type ServerConfig struct {
	ShortID                        uint16  `json:"shortId"`                                  // res 0
	Lifetime                       uint32  `json:"lifetime"`                                 // res 1
	DefaultMinPeriod               *uint32 `json:"defaultMinPeriod,omitempty"`               // res 2
	DefaultMaxPeriod               *uint32 `json:"defaultMaxPeriod,omitempty"`               // res 3
	DisableTimeout                 *uint32 `json:"disableTimeout,omitempty"`                 // res 5
	NotifIfDisabled                bool    `json:"notifIfDisabled"`                          // res 6
	Binding                        string  `json:"binding"`                                  // res 7, "U" when empty
	BootstrapOnRegistrationFailure *bool   `json:"bootstrapOnRegistrationFailure,omitempty"` // res 16
}

// ACLConfig is one /2 instance (Core E.3), Leshan's ACLConfig.
type ACLConfig struct {
	ObjectID         uint16            `json:"objectId"`           // res 0
	ObjectInstanceID uint16            `json:"objectInstanceId"`   // res 1; 65535 = Create rights (BS-25)
	ACLs             map[uint16]uint16 `json:"acls,omitempty"`     // res 2, keyed by ssid; 0 = default (BS-26)
	Owner            uint16            `json:"AccessControlOwner"` // res 3
}

// OSCOREConfig is one /21 instance (Core E.9), Leshan's OscoreObject.
type OSCOREConfig struct {
	MasterSecret  Bytes  `json:"oscoreMasterSecret"`            // res 0
	SenderID      Bytes  `json:"oscoreSenderId"`                // res 1
	RecipientID   Bytes  `json:"oscoreRecipientId"`             // res 2
	AEADAlgorithm *int64 `json:"oscoreAeadAlgorithm,omitempty"` // res 3
	HMACAlgorithm *int64 `json:"oscoreHmacAlgorithm,omitempty"` // res 4
	MasterSalt    Bytes  `json:"oscoreMasterSalt,omitempty"`    // res 5
	IDContext     Bytes  `json:"oscoreIdContext,omitempty"`     // res 6
}

// Write is a raw Bootstrap-Write: nodes under Path (an object, instance or
// resource), for objects the typed fields don't cover (/23, /24, vendor
// objects) or partial updates (BS-22).
type Write struct {
	Path  lwm2m.Path
	Nodes []lwm2m.Node
}

// SequenceKind identifies an operation in an ordered bootstrap session.
type SequenceKind string

const (
	SequenceDiscover SequenceKind = "discover"
	SequenceRead     SequenceKind = "read"
	SequenceDelete   SequenceKind = "delete"
	SequenceWrite    SequenceKind = "write"
)

// SequenceStep selects an operation. Write sends all configured writes; Read
// and Delete use Path. Finish is always sent after the sequence.
type SequenceStep struct {
	Kind SequenceKind
	Path string
}

// BootstrapConfig is what the Bootstrap-Server provisions on one endpoint. Map keys
// are instance IDs. The JSON form is Leshan's BootstrapConfig (the
// Leshan-compatible REST layer decodes straight into it); fields tagged
// "-" are extensions.
type BootstrapConfig struct {
	// ContentFormat forces the Bootstrap-Write format; otherwise the
	// client's pct is used, else TLV (BS-02).
	ContentFormat *lwm2m.ContentFormat `json:"contentFormat,omitempty"`
	// AutoIDForSecurityObject runs a Bootstrap-Discover first and renumbers
	// /0 instances so they never collide with the client's BS account.
	AutoIDForSecurityObject bool                      `json:"autoIdForSecurityObject"`
	ToDelete                []string                  `json:"toDelete"`
	Servers                 map[uint16]ServerConfig   `json:"servers"`
	Security                map[uint16]SecurityConfig `json:"security"`
	ACLs                    map[uint16]ACLConfig      `json:"acls"`
	OSCORE                  map[uint16]OSCOREConfig   `json:"oscore"`

	// Sequence opts into ordered operations instead of the legacy phases. A non-nil
	// empty sequence sends only Finish. It cannot be used with implicit phases,
	// auto IDs, or ACL validation requiring discovery of existing accounts.
	Sequence []SequenceStep `json:"sequence"`
	Writes   []Write        `json:"-"` // sent after the typed instances
	Discover bool           `json:"-"` // Bootstrap-Discover "/" before the deletes (BS-05)
	// DiscoverAfterWrites sends an additional Discover after writes, before reads
	// and Finish. It also writes typed OSCORE instances before Server instances.
	// ACL validation and automatic Security IDs may still require an earlier Discover.
	DiscoverAfterWrites bool     `json:"-"`
	Read                []string `json:"-"` // Bootstrap-Read after the writes: /1, /1/i, /2, /2/i only (BS-06)
	// RefusePack answers Bootstrap-Pack-Request with 4.05 so the client
	// falls back to Bootstrap-Request (BS-12).
	RefusePack bool `json:"-"`
}

// MarshalJSON retains the distinction between an omitted sequence and an
// explicit empty one. Raw writes cannot be represented in this JSON format.
func (c BootstrapConfig) MarshalJSON() ([]byte, error) {
	if c.Sequence != nil && len(c.Writes) != 0 {
		return nil, invalid("ordered sequence with raw writes cannot be persisted as JSON")
	}
	type config BootstrapConfig
	var sequence *[]SequenceStep
	if c.Sequence != nil {
		sequence = &c.Sequence
	}
	return json.Marshal(struct {
		config
		Sequence *[]SequenceStep `json:"sequence,omitempty"`
	}{config: config(c), Sequence: sequence})
}

var ErrInvalidConfig = errors.New("bootstrap: invalid config")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidConfig}, a...)...)
}

// multiFormat reports a format a Bootstrap-Write or -Read may use (BS-03, BS-06).
func multiFormat(f lwm2m.ContentFormat) bool {
	switch f.Canonical() {
	case lwm2m.FormatTLV, lwm2m.FormatSenMLJSON, lwm2m.FormatSenMLCBOR, lwm2m.FormatLwM2MCBOR:
		return true
	}
	return false
}

func validSSID(id uint16) bool { return id != 0 && id != 65535 } // BS-17, Core Tbl 7.4-1

// Validate checks the config against the rules a Bootstrap-Server must
// follow when it provisions a client.
func (c *BootstrapConfig) Validate() error {
	if c.Sequence != nil {
		if c.Discover || c.DiscoverAfterWrites || c.AutoIDForSecurityObject || len(c.ToDelete) > 0 || len(c.Read) > 0 || (len(c.ACLs) > 0 && len(c.Servers) == 0) {
			return invalid("ordered sequence conflicts with implicit phases or discovery-dependent validation")
		}
		for _, step := range c.Sequence {
			switch step.Kind {
			case SequenceDiscover, SequenceWrite:
				if step.Path != "" {
					return invalid("%s does not take a path", step.Kind)
				}
			case SequenceDelete, SequenceRead:
				p, err := lwm2m.ParsePath(step.Path)
				if err != nil || (step.Kind == SequenceDelete && p.Len() > 2) || (step.Kind == SequenceRead && (p.Len() < 1 || p.Len() > 2 || (p.Object() != 1 && p.Object() != 2))) {
					return invalid("invalid %s path %q", step.Kind, step.Path)
				}
			default:
				return invalid("unknown sequence operation %q", step.Kind)
			}
		}
	}
	if c.ContentFormat != nil && !multiFormat(*c.ContentFormat) {
		return invalid("content format %d cannot carry instances (BS-03)", *c.ContentFormat)
	}
	for _, d := range c.ToDelete {
		p, err := lwm2m.ParsePath(d)
		if err != nil || p.Len() > 2 {
			return invalid("toDelete %q: Bootstrap-Delete targets /, /o or /o/i (BS-04)", d)
		}
	}
	for _, r := range c.Read {
		p, err := lwm2m.ParsePath(r)
		if err != nil || p.Len() < 1 || p.Len() > 2 || (p.Object() != 1 && p.Object() != 2) {
			return invalid("read %q: Bootstrap-Read targets /1, /1/i, /2 or /2/i (BS-06)", r)
		}
	}
	bs := 0
	for id, s := range c.Security {
		if s.BootstrapServer {
			bs++
		} else if s.ServerID == nil || !validSSID(*s.ServerID) {
			return invalid("/0/%d: Short Server ID (res 10) must be 1..65534 (BS-17)", id)
		}
		if s.SecurityMode > ModeEST {
			return invalid("/0/%d: security mode %d", id, s.SecurityMode)
		}
		if err := s.checkMode(id); err != nil {
			return err
		}
		// BS-28: an RFC 7252 §6 style URI of at most 255 characters.
		u, err := url.Parse(s.URI)
		if len(s.URI) > 255 || err != nil || u.Scheme == "" || u.Host == "" && u.Opaque == "" {
			return invalid("/0/%d: server URI %q (BS-28)", id, s.URI)
		}
	}
	if bs > 1 {
		return invalid("more than one Bootstrap-Server account (BS-16)")
	}
	for id, s := range c.Servers {
		if !validSSID(s.ShortID) {
			return invalid("/1/%d: Short Server ID must be 1..65534 (BS-17)", id)
		}
	}
	// Partial configurations may refer to accounts already on the client.
	// Check references only when this config provisions a server account.
	accounts := make(map[uint16]bool)
	for _, s := range c.Servers {
		accounts[s.ShortID] = true
	}
	for _, s := range c.Security {
		if !s.BootstrapServer && s.ServerID != nil {
			accounts[*s.ServerID] = true
		}
	}
	for id, a := range c.ACLs {
		if a.ObjectInstanceID == 65535 && a.Owner != 65535 {
			return invalid("/2/%d: object-level Create rights need owner 65535 (BS-25)", id)
		}
		if a.Owner == 0 {
			return invalid("/2/%d: owner 0 is not a Short Server ID", id)
		}
		if len(accounts) > 0 && a.Owner != 65535 && !accounts[a.Owner] {
			return invalid("/2/%d: owner %d has no provisioned server account (BS-26)", id, a.Owner)
		}
		for ssid, rights := range a.ACLs {
			if ssid == 65535 {
				return invalid("/2/%d: ACL for ssid 65535", id)
			}
			if a.ObjectInstanceID == 65535 && rights&16 == 0 {
				return invalid("/2/%d: ACL for ssid %d needs Create bit (BS-25)", id, ssid)
			}
			if len(accounts) > 0 && ssid != 0 && !accounts[ssid] {
				return invalid("/2/%d: ACL for ssid %d has no provisioned server account (BS-26)", id, ssid)
			}
		}
	}
	for _, w := range c.Writes {
		if w.Path.IsRoot() {
			return invalid("raw write on /")
		}
		for _, n := range w.Nodes {
			if !n.Path.HasPrefix(w.Path) {
				return invalid("raw write %s holds %s", w.Path, n.Path)
			}
			if n.Prefix != "" {
				return invalid("raw write %s holds end-device node %s: Bootstrap Information has no Device Objects (GW §8.1)", w.Path, n.PathString())
			}
		}
	}
	// OSC-07: each /0/x/17 links to a /21 instance this config writes, with
	// resources 0-2, and no /21 instance is linked from two /0 instances.
	// ponytail: a link to a /21 instance already on the client (partial
	// update, BS-22) is refused too; relax if a deployment needs it.
	var all []lwm2m.Node
	_, writes := c.plan(nil, false)
	for _, w := range writes {
		all = append(all, w.Nodes...)
	}
	if err := server.CheckOSCORELinks(all); err != nil {
		return invalid("%v", err)
	}
	return nil
}

// hasServerAccount reports a complete LwM2M Server Account: a /0 instance
// with res 1 = false paired with a /1 instance by Short Server ID (BS-16).
func (c *BootstrapConfig) hasServerAccount() bool {
	for _, s := range c.Security {
		if s.BootstrapServer || s.ServerID == nil {
			continue
		}
		for _, srv := range c.Servers {
			if srv.ShortID == *s.ServerID {
				return true
			}
		}
	}
	return false
}

func sortedKeys[V any](m map[uint16]V) []uint16 {
	ks := make([]uint16, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i] < ks[j] })
	return ks
}

// securityIDs assigns /0 instance IDs. bsIDs are the client's BS account
// instances (from Bootstrap-Discover or acc): our BS account goes there,
// and no other instance may land on one of them.
func (c *BootstrapConfig) securityIDs(bsIDs []uint16) map[uint16]uint16 {
	out := map[uint16]uint16{}
	taken := map[uint16]bool{}
	for _, id := range bsIDs {
		taken[id] = true
	}
	var moved []uint16
	for _, id := range sortedKeys(c.Security) {
		switch {
		case c.Security[id].BootstrapServer && len(bsIDs) > 0:
			out[id] = bsIDs[0]
		case taken[id]:
			moved = append(moved, id)
		default:
			out[id] = id
			taken[id] = true
		}
	}
	next := uint16(0)
	for _, id := range moved {
		for taken[next] {
			next++
		}
		out[id] = next
		taken[next] = true
	}
	return out
}

func u32(p *uint32) int64 { return int64(*p) }

// modeUse is T Tbl 5.2.4-1: for each Security Mode, whether /0/x/3 Public
// Key or Identity, /0/x/4 Server Public Key and /0/x/5 Secret Key are
// required (true) or N/A (false).
var modeUse = map[SecurityMode][3]bool{
	ModePSK:   {true, false, true}, // PSK identity, -, PSK
	ModeRPK:   {true, true, true},  // RPK, server RPK, private key
	ModeX509:  {true, true, true},  // certificate, server certificate, private key
	ModeNoSec: {false, false, false},
	ModeEST:   {false, true, false}, // server certificate only; the key stays on the device (EST-03)
}

// checkMode enforces Tbl 5.2.4-1 (SEC-08): a resource the mode needs is
// set, one that is N/A for it is empty.
func (s SecurityConfig) checkMode(id uint16) error {
	use := modeUse[s.SecurityMode]
	for i, v := range [3]Bytes{s.PublicKeyOrID, s.ServerPublicKey, s.SecretKey} {
		switch {
		case use[i] && len(v) == 0:
			return invalid("/0/%d/%d is required in security mode %d (SEC-08)", id, 3+i, s.SecurityMode)
		case !use[i] && len(v) > 0:
			return invalid("/0/%d/%d is N/A in security mode %d (SEC-08)", id, 3+i, s.SecurityMode)
		}
	}
	return nil
}

func (s SecurityConfig) nodes(p lwm2m.Path) []lwm2m.Node {
	r := func(id uint16, v lwm2m.Value) lwm2m.Node { return lwm2m.ValueNode(p.Append(id), v) }
	ns := []lwm2m.Node{r(0, lwm2m.String(s.URI)), r(1, lwm2m.Boolean(s.BootstrapServer)), r(2, lwm2m.Integer(int64(s.SecurityMode)))}
	// BS-24: NoSec leaves 3, 4, 5 null; PSK leaves 4 null; EST leaves 3 and
	// 5 null. We omit null resources (the RECOMMENDED form).
	m := s.SecurityMode
	if m != ModeNoSec && m != ModeEST {
		ns = append(ns, r(3, lwm2m.Opaque(s.PublicKeyOrID)))
	}
	if m != ModeNoSec && m != ModePSK {
		ns = append(ns, r(4, lwm2m.Opaque(s.ServerPublicKey)))
	}
	if m != ModeNoSec && m != ModeEST {
		ns = append(ns, r(5, lwm2m.Opaque(s.SecretKey)))
	}
	if s.SMSSecurityMode != nil {
		ns = append(ns, r(6, lwm2m.Integer(int64(*s.SMSSecurityMode))))
	}
	if s.SMSBindingKeyParameters != nil {
		ns = append(ns, r(7, lwm2m.Opaque(s.SMSBindingKeyParameters)))
	}
	if s.SMSBindingSecretKeys != nil {
		ns = append(ns, r(8, lwm2m.Opaque(s.SMSBindingSecretKeys)))
	}
	if s.SMSServerNumber != nil {
		ns = append(ns, r(9, lwm2m.String(*s.SMSServerNumber)))
	}
	if s.ServerID != nil {
		ns = append(ns, r(10, lwm2m.Integer(int64(*s.ServerID))))
	}
	if s.ClientOldOffTime != nil {
		ns = append(ns, r(11, lwm2m.Integer(u32(s.ClientOldOffTime))))
	}
	if s.BootstrapServerAccountTimeout != nil {
		ns = append(ns, r(12, lwm2m.Integer(u32(s.BootstrapServerAccountTimeout))))
	}
	if s.MatchingType != nil {
		ns = append(ns, r(13, lwm2m.Integer(int64(*s.MatchingType))))
	}
	if s.SNI != "" {
		ns = append(ns, r(14, lwm2m.String(s.SNI)))
	}
	if s.CertificateUsage != nil {
		ns = append(ns, r(15, lwm2m.Integer(int64(*s.CertificateUsage))))
	}
	for id, suite := range s.DTLSTLSCiphersuite {
		ns = append(ns, lwm2m.ValueNode(p.Append(16).Append(uint16(id)), lwm2m.Integer(int64(suite))))
	}
	if s.OSCORE != nil {
		ns = append(ns, r(17, lwm2m.Objlnk(21, *s.OSCORE)))
	}
	return ns
}

func (s ServerConfig) nodes(p lwm2m.Path) []lwm2m.Node {
	r := func(id uint16, v lwm2m.Value) lwm2m.Node { return lwm2m.ValueNode(p.Append(id), v) }
	b := s.Binding
	if b == "" {
		b = "U"
	}
	ns := []lwm2m.Node{r(0, lwm2m.Integer(int64(s.ShortID))), r(1, lwm2m.Integer(int64(s.Lifetime)))}
	if s.DefaultMinPeriod != nil {
		ns = append(ns, r(2, lwm2m.Integer(u32(s.DefaultMinPeriod))))
	}
	if s.DefaultMaxPeriod != nil {
		ns = append(ns, r(3, lwm2m.Integer(u32(s.DefaultMaxPeriod))))
	}
	if s.DisableTimeout != nil {
		ns = append(ns, r(5, lwm2m.Integer(u32(s.DisableTimeout))))
	}
	ns = append(ns, r(6, lwm2m.Boolean(s.NotifIfDisabled)), r(7, lwm2m.String(b)))
	if s.BootstrapOnRegistrationFailure != nil {
		ns = append(ns, r(16, lwm2m.Boolean(*s.BootstrapOnRegistrationFailure)))
	}
	return ns
}

func (a ACLConfig) nodes(p lwm2m.Path) []lwm2m.Node {
	ns := []lwm2m.Node{
		lwm2m.ValueNode(p.Append(0), lwm2m.Integer(int64(a.ObjectID))),
		lwm2m.ValueNode(p.Append(1), lwm2m.Integer(int64(a.ObjectInstanceID))),
	}
	for _, ssid := range sortedKeys(a.ACLs) {
		ns = append(ns, lwm2m.ValueNode(p.Append(2).Append(ssid), lwm2m.Integer(int64(a.ACLs[ssid]))))
	}
	return append(ns, lwm2m.ValueNode(p.Append(3), lwm2m.Integer(int64(a.Owner))))
}

func (o OSCOREConfig) nodes(p lwm2m.Path) []lwm2m.Node {
	r := func(id uint16, v lwm2m.Value) lwm2m.Node { return lwm2m.ValueNode(p.Append(id), v) }
	ns := []lwm2m.Node{r(0, lwm2m.Opaque(o.MasterSecret)), r(1, lwm2m.Opaque(o.SenderID)), r(2, lwm2m.Opaque(o.RecipientID))}
	if o.AEADAlgorithm != nil {
		ns = append(ns, r(3, lwm2m.Integer(*o.AEADAlgorithm)))
	}
	if o.HMACAlgorithm != nil {
		ns = append(ns, r(4, lwm2m.Integer(*o.HMACAlgorithm)))
	}
	if len(o.MasterSalt) > 0 {
		ns = append(ns, r(5, lwm2m.Opaque(o.MasterSalt)))
	}
	if len(o.IDContext) > 0 {
		ns = append(ns, r(6, lwm2m.Opaque(o.IDContext)))
	}
	return ns
}

// plan returns Bootstrap-Deletes and typed Bootstrap-Writes. Normally their
// order is /0, /1, /2, /21; DiscoverAfterWrites moves /21 before /1 in a
// session. Raw writes follow. For a Pack (pack=true) the
// BS account instance and its /21 instance are left out: the client keeps
// its own (BS-15).
func (c *BootstrapConfig) plan(bsIDs []uint16, pack bool) (deletes []lwm2m.Path, writes []Write) {
	for _, d := range c.ToDelete {
		deletes = append(deletes, lwm2m.MustParsePath(d))
	}
	ids := c.securityIDs(bsIDs)
	bsOSCORE := map[uint16]bool{} // the BS account's /21 instance stays out of a Pack too
	for _, id := range sortedKeys(c.Security) {
		s := c.Security[id]
		if pack && s.BootstrapServer {
			if s.OSCORE != nil {
				bsOSCORE[*s.OSCORE] = true
			}
			continue
		}
		p := lwm2m.NewPath(0, ids[id])
		writes = append(writes, Write{p, s.nodes(p)})
	}
	if c.DiscoverAfterWrites && !pack {
		for _, id := range sortedKeys(c.OSCORE) {
			p := lwm2m.NewPath(21, id)
			writes = append(writes, Write{p, c.OSCORE[id].nodes(p)})
		}
	}
	for _, id := range sortedKeys(c.Servers) {
		p := lwm2m.NewPath(1, id)
		writes = append(writes, Write{p, c.Servers[id].nodes(p)})
	}
	for _, id := range sortedKeys(c.ACLs) {
		p := lwm2m.NewPath(2, id)
		writes = append(writes, Write{p, c.ACLs[id].nodes(p)})
	}
	for _, id := range sortedKeys(c.OSCORE) {
		if bsOSCORE[id] || (c.DiscoverAfterWrites && !pack) {
			continue
		}
		p := lwm2m.NewPath(21, id)
		writes = append(writes, Write{p, c.OSCORE[id].nodes(p)})
	}
	return deletes, append(writes, c.Writes...)
}

// packable reports why the config cannot be sent as a Bootstrap-Pack, or
// "" when it can. A Pack replaces every instance of each object it holds
// and nothing else (BS-15), so it needs a Server Account, and every delete
// and raw write must be within an object the Pack replaces as a whole.
func (c *BootstrapConfig) packable(writes []Write) string {
	if c.RefusePack || c.Sequence != nil {
		return "refused by config"
	}
	if !c.hasServerAccount() {
		return "no LwM2M Server Account (BS-15)"
	}
	objs := map[uint16]bool{}
	for _, w := range writes {
		objs[w.Path.Object()] = true
	}
	for _, w := range c.Writes {
		if w.Path.Len() > 2 {
			return "resource-level write " + w.Path.String()
		}
	}
	for _, d := range c.ToDelete {
		p := lwm2m.MustParsePath(d)
		if p.IsRoot() || !objs[p.Object()] {
			return "delete " + d + " outside the Pack"
		}
	}
	return ""
}

// ConfigStore resolves the bootstrap config of an endpoint. Implementations
// must be safe for concurrent use.
type ConfigStore interface {
	Get(ep string) (*BootstrapConfig, bool)
}

// ConfigLister provides a snapshot of endpoint configurations, when supported.
type ConfigLister interface {
	List() map[string]*BootstrapConfig
}

// ErrorConfigStore allows durable stores to report read and decode failures.
// The server uses this optional interface when available.
type ErrorConfigStore interface {
	GetWithError(ep string) (*BootstrapConfig, bool, error)
}

// MemoryConfigStore is an in-memory ConfigStore.
type MemoryConfigStore struct {
	mu sync.RWMutex
	m  map[string]*BootstrapConfig
}

func NewMemoryConfigStore() *MemoryConfigStore {
	return &MemoryConfigStore{m: map[string]*BootstrapConfig{}}
}

// Put validates and stores the config of ep.
func (s *MemoryConfigStore) Put(ep string, c *BootstrapConfig) error {
	if strings.TrimSpace(ep) == "" {
		return invalid("empty endpoint")
	}
	if err := c.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	s.m[ep] = c
	s.mu.Unlock()
	return nil
}

func (s *MemoryConfigStore) Get(ep string) (*BootstrapConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.m[ep]
	return c, ok
}

// List returns a snapshot of the endpoint-to-config mappings.
func (s *MemoryConfigStore) List() map[string]*BootstrapConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	configs := make(map[string]*BootstrapConfig, len(s.m))
	for ep, c := range s.m {
		configs[ep] = c
	}
	return configs
}

// Delete removes the config of ep and reports whether it existed.
func (s *MemoryConfigStore) Delete(ep string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.m[ep]
	delete(s.m, ep)
	return ok
}

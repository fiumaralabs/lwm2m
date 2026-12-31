package server

import (
	"bytes"
	"crypto/x509"
)

// SecurityMode is the transport security a client used (T §5.2, SEC-08).
type SecurityMode uint8

const (
	ModeNoSec SecurityMode = iota
	ModePSK
	ModeRPK
	ModeX509
	ModeOSCORE
	ModeBroker
)

func (m SecurityMode) String() string {
	return [...]string{"nosec", "psk", "rpk", "x509", "oscore", "broker"}[m]
}

// Identity is what the transport authenticated about a peer. It is fixed
// for a DTLS session and compared against the registration (SEC-06).
type Identity struct {
	Mode            SecurityMode
	PSKIdentity     string // ModePSK
	PublicKey       []byte // ModeRPK: SubjectPublicKeyInfo DER
	CertCN          string // ModeX509: leaf certificate Common Name
	Cert            *x509.Certificate
	Addr            string // ModeNoSec: the only identity is the source address
	OSCOREIDContext []byte // ModeOSCORE: context identifier
	OSCORESenderID  []byte // ModeOSCORE: client sender identifier
	OSCOREEndpoint  string // ModeOSCORE: endpoint bound by the verified context
	BrokerPrincipal string // ModeBroker: principal bound by a trusted broker ACL
}

// Equal reports whether two identities name the same authenticated peer.
// NoSec identities are never equal to secured ones.
func (a Identity) Equal(b Identity) bool {
	if a.Mode != b.Mode {
		return false
	}
	switch a.Mode {
	case ModeBroker:
		return a.BrokerPrincipal != "" && a.BrokerPrincipal == b.BrokerPrincipal
	case ModeOSCORE:
		return bytes.Equal(a.OSCOREIDContext, b.OSCOREIDContext) && bytes.Equal(a.OSCORESenderID, b.OSCORESenderID)
	case ModePSK:
		return a.PSKIdentity == b.PSKIdentity
	case ModeRPK:
		return bytes.Equal(a.PublicKey, b.PublicKey)
	case ModeX509:
		return a.Cert != nil && b.Cert != nil && bytes.Equal(a.Cert.Raw, b.Cert.Raw)
	}
	return a.Addr == b.Addr
}

// SameSecurity reports whether a peer with identity b may notify for the
// client a: the same authenticated peer, or both NoSec. A NoSec address can
// change (NAT), and then the token of the observation has to do.
func (a Identity) SameSecurity(b Identity) bool {
	return a.Equal(b) || !a.Secure() && !b.Secure()
}

// Secure reports whether the identity was authenticated by a secure transport, OSCORE, or a trusted broker ACL.
func (a Identity) Secure() bool { return a.Mode != ModeNoSec }

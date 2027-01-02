//go:build !leanudp

package coap

// DefaultUDPTransport serves plain UDP unless WithUDPTransport says otherwise.
// The build tag leanudp changes it, to run the tests on the other transport.
const DefaultUDPTransport = UDPGoCoAP

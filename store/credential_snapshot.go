package store

import "github.com/fiumaralabs/lwm2m/server"

// CredentialSnapshots atomically reads a device's security credential and opaque
// generation. The generation changes when either credential kind changes or the
// device is recreated. The boolean reports whether a security credential exists.
// A missing device returns ErrDeviceNotFound. Generations must only be compared
// for equality and must not be used as secrets.
type CredentialSnapshots interface {
	CredentialSnapshot(tenant, endpoint string) (server.SecurityInfo, [16]byte, bool, error)
}

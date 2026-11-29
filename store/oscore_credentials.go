package store

import (
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
)

// OSCORECredential is an endpoint's OSCORE context and last update time.
type OSCORECredential struct {
	Params    oscore.Params
	UpdatedAt time.Time
}

var ErrDuplicateOSCORERecipient = errors.New("store: OSCORE recipient ID already exists")

// OSCORECredentials is concurrency-safe. Recipient IDs are deployment-wide unique.
// Returned parameters and inputs are owned copies. All returns all tenant/endpoint records.
type OSCORECredentials interface {
	Get(tenant, endpoint string) (OSCORECredential, bool)
	Put(tenant, endpoint string, params oscore.Params) (bool, error)
	Delete(tenant, endpoint string) bool
	All() []OSCORECredentialRecord
}

type OSCORECredentialRecord struct {
	Tenant, Endpoint string
	Credential       OSCORECredential
}

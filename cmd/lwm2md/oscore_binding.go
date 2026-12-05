package main

import (
	"bytes"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func configureDaemonOSCORE(b *coap.Binding, durable *sqlite.Devices) {
	live := b.EnableOSCORE()
	durable.SetCredentialCommitBarrier(live)
	live.CredentialSnapshot = func(endpoint string) (oscore.Params, [16]byte, bool, error) {
		return durable.OSCORECredentialSnapshot("default", endpoint)
	}
	live.Lookup = func(kid []byte, endpoint string) (string, oscore.Params, bool, error) {
		records, err := sqlite.AllOSCORECredentials(durable)
		if err != nil {
			return "", oscore.Params{}, false, err
		}
		for _, record := range records {
			p := record.Credential.Params
			if record.Tenant == "default" && ((endpoint != "" && record.Endpoint == endpoint) || (endpoint == "" && bytes.Equal(kid, p.RecipientID))) {
				p.SequenceStore = durable
				return record.Endpoint, p, true, nil
			}
		}
		return "", oscore.Params{}, false, nil
	}
}

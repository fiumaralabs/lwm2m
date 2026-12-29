package main

import (
	"bytes"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func configureDaemonOSCORE(b *coap.Binding, durable *sqlite.Devices) {
	configureOSCORE(b, durable, durable, func() ([]store.OSCORECredentialRecord, error) {
		return sqlite.AllOSCORECredentials(durable)
	})
}

func configurePostgresDaemonOSCORE(b *coap.Binding, durable *postgresDevices) {
	credentials := durable.db.OSCORECredentials().(*postgres.OSCORECredentials)
	configureOSCORE(b, durable.Devices, durable.db.OSCORESequences(), credentials.AllWithError)
}

type oscoreSnapshotStore interface {
	SetCredentialCommitBarrier(store.CredentialCommitBarrier)
	OSCORECredentialSnapshot(string, string) (oscore.Params, [16]byte, bool, error)
}

func configureOSCORE(b *coap.Binding, durable oscoreSnapshotStore, sequences oscore.SequenceStore, list func() ([]store.OSCORECredentialRecord, error)) {
	live := b.EnableOSCORE()
	durable.SetCredentialCommitBarrier(live)
	live.CredentialSnapshot = func(endpoint string) (oscore.Params, [16]byte, bool, error) {
		return durable.OSCORECredentialSnapshot("default", endpoint)
	}
	live.Lookup = func(kid []byte, endpoint string) (string, oscore.Params, bool, error) {
		records, err := list()
		if err != nil {
			return "", oscore.Params{}, false, err
		}
		for _, record := range records {
			p := record.Credential.Params
			if record.Tenant == "default" && ((endpoint != "" && record.Endpoint == endpoint) || (endpoint == "" && bytes.Equal(kid, p.RecipientID))) {
				p.SequenceStore = sequences
				return record.Endpoint, p, true, nil
			}
		}
		return "", oscore.Params{}, false, nil
	}
}

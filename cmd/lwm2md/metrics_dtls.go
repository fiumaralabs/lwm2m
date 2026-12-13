package main

import (
	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func newMetricsBinding(srv *server.Server) *coap.Binding {
	tracker := newCONTracker(65536)
	return coap.New(srv, coap.WithDTLSHandshakeCallback(obs.Process.DTLSHandshake), coap.WithInboundCONCallback(tracker.observe))
}

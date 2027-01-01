package main

import (
	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func newMetricsBinding(srv *server.Server, opts ...coap.Option) *coap.Binding {
	tracker := newCONTracker(65536)
	return coap.New(srv, append(opts, coap.WithDTLSHandshakeCallback(obs.Process.DTLSHandshake), coap.WithInboundCONCallback(tracker.observe),
		coap.WithInboundDuplicateCallback(obs.Process.InboundCONDuplicate), coap.WithUDPRefusedCallback(obs.Process.UDPRefused))...)
}

package apiv1

import (
	"math"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

// A value that a time series can never hold must not make the device resend
// the notification for ever.
func TestNonFiniteNotificationIsStored(t *testing.T) {
	srv := server.New(server.Config{})
	defer srv.Close()
	records, events := &memory.Observations{}, &memory.Events{}
	d := NewObservationDelivery(srv, records, &memory.State{}, events, "default")
	d.series = NewMemoryTimeSeriesStore()
	if err := records.Create("default", store.Observation{Tenant: "default", ID: "obs_1", Device: "pump", Paths: []string{"/3303/0/5700"}, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	ob := &server.Observation{ID: "token", RegistrationID: "r"}
	d.active["obs_1"] = ob
	for _, v := range []float64{math.NaN(), math.Inf(-1)} {
		nodes := []lwm2m.Node{lwm2m.ValueNode(lwm2m.MustParsePath("/3303/0/5700"), lwm2m.Float(v))}
		err := d.PersistNotification(server.Notification{Registration: &server.Registration{ID: "r", Endpoint: "pump"}, Observation: ob, Response: &server.Response{Nodes: nodes}})
		if err != nil {
			t.Errorf("notification of %v: %v", v, err)
		}
	}
	if got, _, err := events.List("default", store.EventFilter{Limit: 10}); err != nil || len(got) != 2 {
		t.Errorf("%d events, %v; want 2", len(got), err)
	}
}

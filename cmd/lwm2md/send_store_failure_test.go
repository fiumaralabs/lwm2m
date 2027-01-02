package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/codec"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// With registrations in memory a Send is accepted while PostgreSQL is down, so
// only its answer tells the device to keep the values (#1055).
func TestPostgresOutageRefusesSend(t *testing.T) {
	d := startOutageDaemon(t, "-registration-store=memory")
	ep := fmt.Sprintf("send-outage-%d", time.Now().UnixNano())
	c := testclient.New(testclient.Config{Endpoint: ep, Version: "1.1"})
	defer c.Close()
	c.AddObject(3)
	if err := c.Dial(d.coapAddr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if res, err := c.Register(ctx); err != nil || res.Code != codes.Created {
		t.Fatalf("register = %+v, %v", res, err)
	}
	send := func(want codes.Code) {
		t.Helper()
		nodes := []lwm2m.Node{lwm2m.ValueNode(lwm2m.MustParsePath("/3/0/9"), lwm2m.Integer(80))}
		res, err := c.Send(ctx, nodes, lwm2m.FormatSenMLCBOR)
		if err != nil || res.Code != want {
			t.Errorf("Send = %+v, %v; want %v", res, err, want)
		}
	}
	d.proxy.setDown(true)
	const failed = 5
	for range failed {
		send(codes.ServiceUnavailable)
	}
	d.proxy.setDown(false)
	send(codes.Changed)
	d.stop()
	lines := 0
	for line := range strings.Lines(d.logs.String()) {
		if strings.Contains(strings.ToLower(line), "send") || strings.Contains(line, "time series") {
			lines++
		}
	}
	// The stored Send has a line too.
	if lines > failed+1 {
		t.Errorf("%d log lines about %d failed Sends, want at most one each", lines, failed)
	}

	db, err := postgres.OpenDB(os.Getenv("LWM2M_POSTGRES_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	events, _, err := db.Events().List("default", store.EventFilter{Type: "lwm2m.send", Device: ep, Limit: 10})
	if err != nil || len(events) != 1 {
		t.Errorf("%d send events, %v; want 1", len(events), err)
	}
}

// A value that a time series can never hold must not make the device resend
// for ever.
func TestNonFiniteValueIsAccepted(t *testing.T) {
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	regs := server.NewMemoryStore()
	regs.Add(&server.Registration{ID: "r", Endpoint: "e", Version: "1.1", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3303}}})
	srv, _, executor, dispatcher := newDaemon(server.Config{Store: regs}, leshanapi.New(leshanapi.Options{}), apiv1.Keys{}, &memory.Devices{})
	putPSK(t, srv, "e", id)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	cf := lwm2m.FormatLwM2MCBOR
	c, err := codec.For(cf)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []float64{math.NaN(), math.Inf(1)} {
		body, err := c.Encode(lwm2m.Root, []lwm2m.Node{lwm2m.ValueNode(lwm2m.MustParsePath("/3303/0/5700"), lwm2m.Float(v))})
		if err != nil {
			t.Fatal(err)
		}
		r, after := srv.HandleUplink(receiptPeer{id: id}, &server.Message{Code: codes.POST, Path: "/dp", Format: &cf, Payload: body})
		after()
		if r.Code != codes.Changed {
			t.Errorf("Send of %v = %v, want 2.04", v, r.Code)
		}
	}
}

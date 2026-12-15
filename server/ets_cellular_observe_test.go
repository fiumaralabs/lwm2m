package server_test

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// The ETS scenarios use simulated clients over UDP, not cellular hardware.
type cellularObservation struct {
	id                 int
	initial, changed   lwm2m.Value
	pmin, pmax         time.Duration
	ob                 *server.Observation
	started, changedAt time.Time
	count              int
}

func etsCellularObserve(t *testing.T, ep string, cases []cellularObservation) {
	t.Helper()
	h := newHarness(t)
	c, _ := etsCellularClient(t, h, ep, true)
	etsCellularDiscover(t, h, c, ep)
	format := lwm2m.FormatTLV
	for i := range cases {
		tc := &cases[i]
		path := fmt.Sprintf("/10/0/%d", tc.id)
		attrs := []string{fmt.Sprintf("pmin=%d", int(tc.pmin/time.Second)), fmt.Sprintf("pmax=%d", int(tc.pmax/time.Second))}
		etsWriteAttrs(t, h, c, ep, path, attrs...)
		if got := c.Attributes(p(path)); !slices.Equal(got, attrs) {
			t.Fatalf("%s attributes = %v, want %v", path, got, attrs)
		}
		tc.started = time.Now()
		ob, initial, err := h.srv.Observe(h.ctx, ep, p(path), server.ObserveOptions{Accept: &format})
		mustResp(t, initial, err, "2.05")
		if ob == nil {
			t.Fatalf("%s missing observation", path)
		}
		tc.ob = ob
		req, ok := c.LastRequest()
		if !ok || req.Code != codes.GET || req.Path != path || req.Observe == nil || *req.Observe != 0 {
			t.Fatalf("observe request = %+v", req)
		}
		etsConnValues(t, initial, []lwm2m.Node{lwm2m.ValueNode(p(path), tc.initial)})
	}
	for _, tc := range cases {
		c.Set(p(fmt.Sprintf("/10/0/%d", tc.id)), tc.changed)
	}
	deadline := time.NewTimer(45 * time.Second)
	defer deadline.Stop()
	remaining := len(cases) * 2
	for remaining > 0 {
		select {
		case event := <-h.ev.ch:
			n, ok := event.(server.Notification)
			if !ok {
				continue
			}
			for i := range cases {
				tc := &cases[i]
				if n.Observation.ID != tc.ob.ID {
					continue
				}
				now := time.Now()
				if n.Response.Code != codes.Content {
					t.Fatalf("notification code = %v", n.Response.Code)
				}
				path := p(fmt.Sprintf("/10/0/%d", tc.id))
				want := tc.changed
				if want.Type == lwm2m.TypeFloat {
					var b [8]byte
					binary.BigEndian.PutUint64(b[:], math.Float64bits(want.Float))
					want = lwm2m.Opaque(b[:])
				}
				etsConnValues(t, n.Response, []lwm2m.Node{lwm2m.ValueNode(path, want)})
				if tc.count == 0 {
					if elapsed := now.Sub(tc.started); elapsed < tc.pmin-250*time.Millisecond {
						t.Fatalf("%s changed notification after %v, pmin %v", path, elapsed, tc.pmin)
					}
					tc.changedAt = now
				} else if tc.count == 1 {
					if elapsed := now.Sub(tc.changedAt); elapsed < tc.pmax-250*time.Millisecond || elapsed > tc.pmax+3*time.Second {
						t.Fatalf("%s periodic notification after %v, pmax %v", path, elapsed, tc.pmax)
					}
				}
				if tc.count < 2 {
					tc.count++
					remaining--
				}
			}
		case <-deadline.C:
			t.Fatalf("missing notifications: %+v", cases)
		}
	}
}

func TestETSCellularObservePSM(t *testing.T) {
	etsCellularObserve(t, "ets-1203", []cellularObservation{
		{id: 13, initial: lwm2m.Unsigned(3), changed: lwm2m.Unsigned(2), pmin: 5 * time.Second, pmax: 15 * time.Second},
		{id: 14, initial: lwm2m.Unsigned(1), changed: lwm2m.Unsigned(2), pmin: 10 * time.Second, pmax: 20 * time.Second},
	})
}

func TestETSCellularObserveTimers(t *testing.T) {
	etsCellularObserve(t, "ets-1204", []cellularObservation{
		{id: 4, initial: lwm2m.Integer(3600), changed: lwm2m.Integer(3601), pmin: 5 * time.Second, pmax: 15 * time.Second},
		{id: 5, initial: lwm2m.Integer(600), changed: lwm2m.Integer(601), pmin: 10 * time.Second, pmax: 20 * time.Second},
		{id: 8, initial: lwm2m.Opaque([]byte{0x40, 0x34, 0x7a, 0xe1, 0x47, 0xae, 0x14, 0x7b}), changed: lwm2m.Float(21.5), pmin: 5 * time.Second, pmax: 15 * time.Second},
		{id: 9, initial: lwm2m.Opaque([]byte{0x40, 0x49, 0x99, 0x99, 0x99, 0x99, 0x99, 0x9a}), changed: lwm2m.Float(52.5), pmin: 10 * time.Second, pmax: 20 * time.Second},
	})
}

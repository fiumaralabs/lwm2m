package main

import (
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/server"
)

func TestCoAPInboundRetransmissionMetrics(t *testing.T) {
	scrape := func() uint64 {
		t.Helper()
		w := httptest.NewRecorder()
		obs.New(nil, nil, true, &obs.Process).ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		const prefix = `lwm2m_coap_retransmissions_total{direction="inbound"} `
		for _, line := range strings.Split(w.Body.String(), "\n") {
			if strings.HasPrefix(line, prefix) {
				n, err := strconv.ParseUint(strings.TrimPrefix(line, prefix), 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		return 0
	}
	srv := server.New(server.Config{})
	defer srv.Close()
	binding := newMetricsBinding(srv)
	defer binding.Close()
	addr, err := binding.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("udp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	before := scrape()
	// GET /.well-known/core with a fixed message ID.
	packet := append([]byte{0x40, 0x01, 0x12, 0x34, 0xbb}, []byte(".well-known")...)
	packet = append(packet, 0x04, 'c', 'o', 'r', 'e')
	for i := 0; i < 3; i++ {
		if _, err := conn.Write(packet); err != nil {
			t.Fatal(err)
		}
		if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 1500)
		if _, err := conn.Read(buf); err != nil {
			t.Fatal(err)
		}
		if got, want := scrape(), before+uint64(i); got != want {
			t.Fatalf("after exchange %d: inbound retransmissions = %d, want %d", i+1, got, want)
		}
	}
}

func TestCONTrackerCapacityAndExpiry(t *testing.T) {
	tracker := newCONTracker(2)
	now := time.Unix(1000, 0)
	tracker.now = func() time.Time { return now }
	peer := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1234}
	other := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1235}
	tracker.observe(peer, 1)
	tracker.observe(peer, 2)
	tracker.observe(peer, 1)
	tracker.observe(other, 1)
	if len(tracker.entries) != 2 || tracker.entries[conKey{peer: "udp:" + peer.String(), mid: 2}] != nil {
		t.Fatal("tracker did not evict least recently used entry at capacity")
	}
	now = now.Add(conExchangeLifetime)
	tracker.observe(peer, 1)
	entry := tracker.entries[conKey{peer: "udp:" + peer.String(), mid: 1}].Value.(conEntry)
	if !entry.expires.Equal(now.Add(conExchangeLifetime)) {
		t.Fatal("expired entry was not replaced at exchange lifetime")
	}
}

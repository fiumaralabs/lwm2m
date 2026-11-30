package main

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func TestDTLSHandshakeMetrics(t *testing.T) {
	scrape := func() string {
		w := httptest.NewRecorder()
		obs.New(nil, nil, true, &obs.Process).ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		return w.Body.String()
	}
	before := scrape()
	value := func(text string) uint64 {
		t.Helper()
		for _, line := range strings.Split(text, "\n") {
			if n, ok := strings.CutPrefix(line, "lwm2m_dtls_handshakes_total "); ok {
				v, err := strconv.ParseUint(n, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
		}
		t.Fatal("missing DTLS counter")
		return 0
	}
	initial := value(before)
	srv := server.New(server.Config{})
	defer srv.Close()
	key := []byte("0123456789abcdef")
	if err := srv.Security().Put(server.SecurityInfo{Endpoint: "private-endpoint", PSKIdentity: "private-identity", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	binding := newMetricsBinding(srv)
	defer binding.Close()
	addr, err := binding.ListenDTLS("127.0.0.1:0", coap.DTLSConfig{})
	if err != nil {
		t.Fatal(err)
	}
	client, err := dtlscoap.Dial(addr.String(), testclient.PSKConfig("private-identity", key))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	response, err := client.Get(ctx, "/")
	if err != nil {
		t.Fatal(err)
	}
	client.ReleaseMessage(response)
	after := scrape()
	if !strings.Contains(after, "# TYPE lwm2m_dtls_handshakes_total counter\n") || value(after) != initial+1 {
		t.Fatalf("successful handshake did not increment counter; before=%q after=%q", before, after)
	}
	if strings.Contains(after, "private-identity") || strings.Contains(after, "private-endpoint") {
		t.Fatal("identity leaked in metrics")
	}
}

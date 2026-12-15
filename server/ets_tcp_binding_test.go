package server_test

import (
	"io"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSTCPBindingRegistration exercises ETS 1.1-int-106 with a simulated client.
func TestETSTCPBindingRegistration(t *testing.T) {
	h := newHarness(t)
	addr, err := h.coap.ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	// Observe the first frame in each direction without changing the stream.
	first := make(chan [2]byte, 2)
	errCh := make(chan error, 1)
	go func() {
		client, err := proxy.Accept()
		if err != nil {
			errCh <- err
			return
		}
		defer client.Close()
		upstream, err := net.Dial("tcp", addr.String())
		if err != nil {
			errCh <- err
			return
		}
		defer upstream.Close()
		done := make(chan struct{}, 2)
		forward := func(dst, src net.Conn) {
			defer func() { done <- struct{}{} }()
			var header [2]byte
			if _, err := io.ReadFull(src, header[:]); err != nil {
				return
			}
			first <- header
			if _, err := dst.Write(header[:]); err != nil {
				return
			}
			_, _ = io.Copy(dst, src)
		}
		go forward(upstream, client)
		go forward(client, upstream)
		<-done
	}()
	c := testclient.NewTCP(testclient.Config{Endpoint: "ets-106", Version: "1.1", Lifetime: 300, Binding: "T"})
	for _, path := range []string{"/0/0/0", "/1/0/0", "/3/0/0", "/21/0/0"} {
		c.Set(lwm2m.MustParsePath(path), lwm2m.Integer(1))
	}
	if err := c.Dial(proxy.Addr().String(), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	for i := 0; i < 2; i++ {
		select {
		case header := <-first:
			// With a short length, the code follows the first byte directly.
			if header[0]>>4 >= 13 || codes.Code(header[1]) != codes.CSM {
				t.Fatalf("first TCP frame = % x, want CSM", header)
			}
		case err := <-errCh:
			t.Fatal(err)
		case <-h.ctx.Done():
			t.Fatal("timed out waiting for CSM")
		}
	}
	if got, want := c.RegisterQuery(), []string{"ep=ets-106", "lt=300", "lwm2m=1.1", "b=T"}; !slices.Equal(got, want) {
		t.Fatalf("query = %v, want %v", got, want)
	}
	if got, want := c.ObjectLinks(), "</1/0>,</3/0>"; got != want {
		t.Fatalf("object links = %q, want %q", got, want)
	}
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	if len(r.Location) != 2 || r.Location[0] != "rd" || r.Location[1] == "" {
		t.Fatalf("location = %v", r.Location)
	}
	reg, ok := h.srv.Store().ByEndpoint("ets-106")
	if !ok || reg.Peer() == nil || reg.Binding != "T" || reg.Peer().Binding() != "T" || reg.Version != "1.1" || reg.Lifetime != 300*time.Second || reg.RawLinks != "</1/0>,</3/0>" || reg.ID != r.Location[1] || !reg.HasInstance(1, 0) || !reg.HasInstance(3, 0) || reg.HasObject(0) || reg.HasObject(21) {
		t.Fatalf("registration = %+v", reg)
	}
}

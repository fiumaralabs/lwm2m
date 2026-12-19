package server_test

import (
	"bytes"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/udp/coder"
)

type firmwareBlock struct {
	number int64
	more   bool
}

// firmwareProxy relays real UDP traffic and records incoming Block1 options
// before go-coap reassembles them. It is not a physical or third-party client.
func firmwareProxy(t *testing.T, h *harness) func() []firmwareBlock {
	t.Helper()
	clientSide, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := net.ResolveUDPAddr("udp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	serverSide, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var peer *net.UDPAddr
	var blocks []firmwareBlock
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := clientSide.ReadFromUDP(buf)
			if err != nil {
				return
			}
			mu.Lock()
			peer = from
			mu.Unlock()
			_, _ = serverSide.Write(buf[:n])
		}
	}()
	go func() {
		buf := make([]byte, 65535)
		for {
			n, err := serverSide.Read(buf)
			if err != nil {
				return
			}
			m := message.Message{Options: make(message.Options, 0, 32)}
			if _, err := coder.DefaultCoder.Decode(buf[:n], &m); err == nil && m.Code == codes.PUT {
				path, _ := m.Options.Path()
				if path == "/5/0/0" {
					if raw, err := m.Options.GetUint32(message.Block1); err == nil {
						_, number, more, err := blockwise.DecodeBlockOption(raw)
						if err == nil {
							mu.Lock()
							blocks = append(blocks, firmwareBlock{number, more})
							mu.Unlock()
						}
					}
				}
			}
			mu.Lock()
			dst := peer
			mu.Unlock()
			if dst != nil {
				_, _ = clientSide.WriteToUDP(buf[:n], dst)
			}
		}
	}()
	t.Cleanup(func() { _ = clientSide.Close(); _ = serverSide.Close() })
	h.addr = clientSide.LocalAddr().String()
	return func() []firmwareBlock { mu.Lock(); defer mu.Unlock(); return append([]firmwareBlock(nil), blocks...) }
}

func TestETSFirmwarePushInstall(t *testing.T) {
	h := newHarness(t)
	blocks := firmwareProxy(t, h)
	verified := make(chan struct{})
	continueVerify := make(chan struct{})
	c := h.device(testclient.Config{Endpoint: "ets-770", Version: "1.1"})
	f := testclient.NewFirmware(c, testclient.FirmwareConfig{Version: "1.1", Delivery: 1, Verify: func([]byte) int64 { close(verified); <-continueVerify; return 0 }})
	t.Cleanup(f.Close)
	t.Cleanup(func() {
		select {
		case <-continueVerify:
		default:
			close(continueVerify)
		}
	})
	r, err := f.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	etsFirmwarePush(t, h, c, "ets-770", []byte{0})
	image := bytes.Repeat([]byte("firmware image"), 300)
	etsFirmwarePush(t, h, c, "ets-770", image)
	select {
	case <-verified:
	case <-h.ctx.Done():
		t.Fatal("verification did not start")
	}
	state := etsFirmwareRead(t, h, "ets-770")
	etsFirmwareHas(t, state, "/5/0/3", lwm2m.Integer(1))
	etsFirmwareHas(t, state, "/5/0/5", lwm2m.Integer(0))
	got := blocks()
	if len(got) < 2 {
		t.Fatalf("got %d Block1 datagrams, want multiple", len(got))
	}
	for i, b := range got {
		if b.number != int64(i) || b.more != (i < len(got)-1) {
			t.Fatalf("Block1 sequence = %+v", got)
		}
	}
	if !bytes.Equal(f.Package(), image) {
		t.Fatal("reassembled package differs")
	}
	close(continueVerify)
	deadline := time.Now().Add(3 * time.Second)
	for {
		state = etsFirmwareRead(t, h, "ets-770")
		if slices.ContainsFunc(state.Nodes, func(n lwm2m.Node) bool { return n.Path == p("/5/0/3") && n.Value.Equal(lwm2m.Integer(2)) }) {
			etsFirmwareHas(t, state, "/5/0/3", lwm2m.Integer(2))
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("download did not complete")
		}
		time.Sleep(10 * time.Millisecond)
	}
	etsFirmwareHas(t, state, "/5/0/5", lwm2m.Integer(0))
	resp, err := h.srv.Execute(h.ctx, "ets-770", p("/5/0/2"), "")
	mustResp(t, resp, err, "2.04")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.POST || req.Path != "/5/0/2" {
		t.Fatalf("execute request = %+v", req)
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		state = etsFirmwareRead(t, h, "ets-770")
		if slices.ContainsFunc(state.Nodes, func(n lwm2m.Node) bool { return n.Path == p("/5/0/5") && n.Value.Equal(lwm2m.Integer(1)) }) {
			etsFirmwareHas(t, state, "/5/0/3", lwm2m.Integer(0))
			etsFirmwareHas(t, state, "/5/0/5", lwm2m.Integer(1))
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("install did not complete")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestETSFirmwareInstallWithoutPackage(t *testing.T) {
	h := newHarness(t)
	c, _ := etsFirmwarePushClient(t, h, "ets-772")
	before := etsFirmwareRead(t, h, "ets-772")
	etsFirmwareHas(t, before, "/5/0/3", lwm2m.Integer(0))
	etsFirmwareHas(t, before, "/5/0/5", lwm2m.Integer(0))
	resp, err := h.srv.Execute(h.ctx, "ets-772", p("/5/0/2"), "")
	if err != nil || resp == nil || resp.Code != codes.MethodNotAllowed || resp.Success() {
		t.Fatalf("execute response = %+v, error = %v; want unsuccessful 4.05", resp, err)
	}
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.POST || req.Path != "/5/0/2" {
		t.Fatalf("execute request = %+v", req)
	}
	state, err := h.srv.Read(h.ctx, "ets-772", p("/5/0/3"), server.ReadOptions{})
	mustResp(t, state, err, "2.05")
	etsFirmwareHas(t, state, "/5/0/3", lwm2m.Integer(0))
	after := etsFirmwareRead(t, h, "ets-772")
	etsFirmwareHas(t, after, "/5/0/5", lwm2m.Integer(0))
}

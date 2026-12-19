package testclient

import (
	"net"
	"testing"
)

func TestDialDTLSUsesIPv4SocketForIPv4Peer(t *testing.T) {
	c := New(Config{})
	if err := c.DialDTLS("127.0.0.1:5684", PSKConfig("device", []byte("0123456789abcdef"))...); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	addr, ok := c.LocalAddr().(*net.UDPAddr)
	if !ok || addr.IP.To4() == nil {
		t.Fatalf("IPv4 peer requires an IPv4 local socket, got %v", c.LocalAddr())
	}
}

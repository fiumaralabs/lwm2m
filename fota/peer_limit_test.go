package fota_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/fota"
	"github.com/fiumaralabs/lwm2m/internal/conntest"
)

// A plain UDP listener at its limit of peers closes idle ones for new ones.
func TestFileServerPeerLimit(t *testing.T) {
	fs := fota.NewFileServer()
	fs.MaxPeers = 2
	t.Cleanup(func() { _ = fs.Close() })
	a, err := fs.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if conntest.PeerLimit(t, a.String(), 6) == 0 {
		t.Error("6 addresses were served at once, want at most 2 kept")
	}
}

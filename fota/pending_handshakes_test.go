package fota_test

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/fota"
	"github.com/fiumaralabs/lwm2m/internal/conntest"
)

func TestFileServerPendingHandshakeLimit(t *testing.T) {
	conntest.PendingLimit(t, func(t *testing.T, limit, n int, wait time.Duration) int {
		fs := fota.NewFileServer()
		fs.MaxPendingHandshakes = limit
		t.Cleanup(func() { _ = fs.Close() })
		return conntest.DTLSHandshakes(t, n, wait, fs.ListenDTLS)
	})
}

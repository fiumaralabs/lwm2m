//go:build darwin || linux

package postgres

import (
	"context"
	"net"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
)

// Without keepalive a connection that dies while a caller waits on it is only
// closed by the call timeout, and an idle one keeps its place. The values also
// differ from Go's own default, which takes over two minutes.
func TestClientKeepAlive(t *testing.T) {
	// The syscall package does not name all of these on macOS.
	options := map[string][2]int{"idle": {4, 15}, "interval": {5, 5}, "count": {6, 3}}
	if runtime.GOOS == "darwin" {
		options = map[string][2]int{"idle": {0x10, 15}, "interval": {0x101, 5}, "count": {0x102, 3}}
	}
	conn, err := limitedPool(t, 5*time.Second).db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = conn.Raw(func(driverConn any) error {
		tcp, ok := driverConn.(*stdlib.Conn).Conn().PgConn().Conn().(*net.TCPConn)
		if !ok {
			t.Skip("needs a DSN with a TCP host and without TLS")
		}
		raw, err := tcp.SyscallConn()
		if err != nil {
			return err
		}
		return raw.Control(func(fd uintptr) {
			if on, err := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_KEEPALIVE); err != nil || on == 0 {
				t.Errorf("keepalive = %d, %v; want it on", on, err)
			}
			for name, o := range options {
				if got, err := syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, o[0]); err != nil || got != o[1] {
					t.Errorf("keepalive %s = %d, %v; want %d", name, got, err, o[1])
				}
			}
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

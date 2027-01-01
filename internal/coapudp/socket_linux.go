package coapudp

import (
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// defaultReaders is how many sockets, each with a reader, a listener has. The
// kernel spreads devices over them by address and port.
func defaultReaders() int { return runtime.GOMAXPROCS(0) }

func sharePort(_, _ string, c syscall.RawConn) error {
	var err error
	if e := c.Control(func(fd uintptr) {
		err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
	}); e != nil {
		return e
	}
	return err
}

//go:build !linux

package coapudp

import (
	"errors"
	"syscall"
)

// defaultReaders is 1: elsewhere SO_REUSEPORT does not spread UDP traffic over
// the sockets.
func defaultReaders() int { return 1 }

func sharePort(_, _ string, _ syscall.RawConn) error {
	return errors.New("coapudp: several sockets on one port need Linux")
}

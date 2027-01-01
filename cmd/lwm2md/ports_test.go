package main

import (
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
)

// Ports for a daemon that a test starts, and restarts, on a fixed address.
// They lie below the ephemeral ranges of Linux (from 32768) and macOS (from
// 49152): a port the system picked for ":0" can go to any other socket between
// the moment the test releases it and the moment the daemon opens it (#1022).
// Each is handed out once per run of the test binary; the process ID makes
// concurrent runs start at different ports.
const firstPort, ports = 20000, 12000

var nextPort atomic.Uint32

func init() { nextPort.Store(uint32(os.Getpid()) * 199 % ports) }

func freeAddr(t *testing.T, listen func(addr string) error) string {
	t.Helper()
	var err error
	for range 100 {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(firstPort+int(nextPort.Add(1)%ports)))
		if err = listen(addr); err == nil {
			return addr
		}
	}
	t.Fatal(err)
	return ""
}

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	return freeAddr(t, func(addr string) error {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		return l.Close()
	})
}

func freeUDPAddr(t *testing.T) string {
	t.Helper()
	return freeAddr(t, func(addr string) error {
		l, err := net.ListenPacket("udp", addr)
		if err != nil {
			return err
		}
		return l.Close()
	})
}

package coapudp

// Peer is one address of a device.
type Peer struct {
	backlog backlog
}

// message is a datagram that waits to be handled.
type message struct{}

// release gives back the buffers of t, which is not used after it.
func (t *task) release() {}

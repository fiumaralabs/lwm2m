package coap

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/gorilla/websocket"
)

// Test the public binding through its actual CoAP-over-WebSocket stack.
func TestWebSocketRaisedCapEndToEnd(t *testing.T) {
	s := server.New(server.Config{})
	defer s.Close()
	b := New(s, WithMaxWebSocketMessage(2<<20))
	defer b.Close()
	httpServer := httptest.NewServer(b.WebSocketHandler())
	defer httpServer.Close()
	d := websocket.Dialer{Subprotocols: []string{"coap"}}
	ws, _, err := d.Dial("ws"+strings.TrimPrefix(httpServer.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, _, err = ws.ReadMessage(); err != nil {
		t.Fatal(err)
	} // server CSM
	msg := []byte{0, 1, 0xb7, 'm', 'i', 's', 's', 'i', 'n', 'g', 0xff}
	msg = append(msg, bytes.Repeat([]byte{'a'}, (1<<20)+1)...)
	if err = ws.WriteMessage(websocket.BinaryMessage, msg); err != nil {
		t.Fatal(err)
	}
	_, reply, err := ws.ReadMessage()
	if err != nil {
		t.Fatalf("raised cap message was not processed: %v", err)
	}
	if len(reply) < 2 || reply[1] != 132 {
		t.Fatalf("got %x, want CoAP 4.04", reply[:min(16, len(reply))])
	}
}

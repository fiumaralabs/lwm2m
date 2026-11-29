package coapws

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestMessageCaps(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limit  int64
		size   int
		reject bool
	}{
		{"default", 0, (1 << 20) + 1, true},
		{"default_exact", 0, 1 << 20, false},
		{"lowered", 32, 33, true},
		{"lowered_exact", 32, 32, false},
		{"raised", 2 << 20, (1 << 20) + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := make(chan error, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					result <- err
					return
				}
				var opts []Option
				if tc.limit != 0 {
					opts = append(opts, WithMaxMessage(tc.limit))
				}
				conn := NewConn(ws, opts...)
				defer conn.Close()
				_, err = conn.Read(make([]byte, 16))
				result <- err
			}))
			defer srv.Close()
			ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ws.Close()
			data := bytes.Repeat([]byte{1}, tc.size)
			data[0] = 0
			data[1] = 1
			if err = ws.WriteMessage(websocket.BinaryMessage, data); err != nil {
				t.Fatal(err)
			}
			err = <-result
			if (err != nil) != tc.reject {
				t.Fatalf("read error %v, reject=%v", err, tc.reject)
			}
		})
	}
}

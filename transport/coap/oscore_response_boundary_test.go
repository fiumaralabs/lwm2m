package coap

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type responseBoundaryWire struct {
	*cleanupWire
	ready, release chan struct{}
}

func (w *responseBoundaryWire) ExchangeCoAP(ctx context.Context, req message.Message) (message.Message, error) {
	resp, err := w.cleanupWire.ExchangeCoAP(ctx, req)
	close(w.ready)
	<-w.release
	return resp, err
}

func TestOSCOREResponseCredentialCommitBoundary(t *testing.T) {
	for _, mutation := range []string{"replace", "delete", "same", "nil", "interleaved"} {
		t.Run(mutation, func(t *testing.T) {
			o := &OSCORE{Responder: &oscore.Responder{}}
			cp := clientParams("client")
			client, err := oscore.New(cp)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			generation := [16]byte{1}
			exists := true
			var pause atomic.Bool
			reached, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			if mutation != "nil" {
				o.CredentialSnapshot = func(string) (oscore.Params, [16]byte, bool, error) {
					mu.Lock()
					gen, ok := generation, exists
					mu.Unlock()
					if pause.CompareAndSwap(true, false) {
						close(reached)
						<-release
					}
					return cp.Reverse(), gen, ok, nil
				}
			}
			if err := o.Put("device", cp.Reverse()); err != nil {
				t.Fatal(err)
			}
			e, _ := o.Get("device")
			wire := &responseBoundaryWire{cleanupWire: &cleanupWire{client: client}, ready: make(chan struct{}), release: make(chan struct{})}
			var wireOnce sync.Once
			defer wireOnce.Do(func() { close(wire.release) })
			peer := o.wirePeer(wire, e)
			commit := func() {
				o.Lock()
				defer o.Unlock()
				mu.Lock()
				defer mu.Unlock()
				switch mutation {
				case "replace", "interleaved":
					generation[0]++
				case "delete":
					exists = false
				}
			}
			type result struct {
				msg *server.Message
				err error
			}
			done := make(chan result, 1)
			if mutation == "interleaved" {
				pause.Store(true)
			}
			if mutation == "nil" {
				o.Lock()
				defer o.Unlock()
			}
			go func() {
				msg, err := peer.Exchange(context.Background(), &server.Message{Code: codes.GET})
				done <- result{msg, err}
			}()
			select {
			case <-wire.ready:
			case <-time.After(5 * time.Second):
				t.Fatal("protected response not ready")
			}
			if mutation == "replace" || mutation == "delete" {
				commit()
			}
			wireOnce.Do(func() { close(wire.release) })
			if mutation == "interleaved" {
				select {
				case <-reached:
				case <-time.After(5 * time.Second):
					t.Fatal("response did not reach snapshot")
				}
				committed := make(chan struct{})
				go func() { commit(); close(committed) }()
				select {
				case <-committed:
					t.Error("credential commit crossed response acceptance")
				case <-time.After(100 * time.Millisecond):
				}
				releaseOnce.Do(func() { close(release) })
				select {
				case <-committed:
				case <-time.After(5 * time.Second):
					t.Fatal("commit blocked")
				}
			}
			select {
			case got := <-done:
				if mutation == "replace" || mutation == "delete" {
					if got.msg != nil || !errors.Is(got.err, ErrOSCOREContextRevoked) {
						t.Fatalf("stale response accepted: %+v, %v", got.msg, got.err)
					}
				} else if got.err != nil || got.msg == nil || string(got.msg.Payload) != "ok" {
					t.Fatalf("response: %+v, %v", got.msg, got.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("exchange blocked")
			}
		})
	}
}

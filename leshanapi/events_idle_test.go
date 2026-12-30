package leshanapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/model"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestEventIdleAllocations(t *testing.T) {
	a := New(Options{Schema: server.NewModels(model.Default()).Schema})
	r := &server.Registration{ID: "id", Endpoint: "ep", Version: "1.1", Lifetime: time.Hour,
		Objects: []link.Object{{ID: 1, Version: "1.1", Instances: []uint16{0}}, {ID: 3, Instances: []uint16{0}}}}
	nodes := []lwm2m.Node{lwm2m.ValueNode(mp("/3/0/0"), lwm2m.String("Zephyr"))}
	resp := &server.Response{Code: codes.Content, Nodes: nodes}
	for name, e := range map[string]server.Event{
		"registered":   server.Registered{Registration: r},
		"updated":      server.Updated{Registration: r, Previous: *r},
		"deregistered": server.Deregistered{Registration: r},
		"awake":        server.Awake{Registration: r},
		"notification": server.Notification{Registration: r, Observation: &server.Observation{Paths: []lwm2m.Path{mp("/3/0/0")}}, Response: resp},
		"composite":    server.Notification{Registration: r, Observation: &server.Observation{Paths: []lwm2m.Path{mp("/3/0/0")}, Composite: true}, Response: resp},
		"send":         server.SendReceived{Registration: r, Nodes: nodes},
	} {
		if n := testing.AllocsPerRun(200, func() { a.OnEvent(e) }); n != 0 {
			t.Errorf("%s: %v allocations with no subscriber, want 0", name, n)
		}
	}
	// REQUEST_RESPONSE events go to publish directly.
	var data any = delayedResponse{Endpoint: "ep", ID: "id", Delayed: true}
	if n := testing.AllocsPerRun(200, func() { a.hub.publish("REQUEST_RESPONSE", "ep", data) }); n != 0 {
		t.Errorf("publish: %v allocations with no subscriber, want 0", n)
	}
}

// joinWriter records a stream and calls joined when the headers are flushed.
type joinWriter struct {
	header http.Header
	once   sync.Once
	joined func()
	frames chan []byte
}

func (w *joinWriter) Header() http.Header { return w.header }
func (w *joinWriter) WriteHeader(int)     {}
func (w *joinWriter) Flush()              { w.once.Do(w.joined) }
func (w *joinWriter) Write(b []byte) (int, error) {
	w.frames <- bytes.Clone(b)
	return len(b), nil
}

// A subscriber that joins while events are emitted gets every event emitted
// after its response headers, without gaps.
func TestEventStreamJoin(t *testing.T) {
	const total, tail = 200, 20 // Below the subscriber's buffer, so none are dropped.
	overlapped := 0
	for range 50 {
		a := New(Options{Heartbeat: time.Hour})
		var emitted atomic.Int64
		var floor int64
		joined, start := make(chan struct{}), make(chan struct{})
		w := &joinWriter{header: http.Header{}, frames: make(chan []byte, total), joined: func() {
			floor = emitted.Load()
			close(joined)
		}}
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			a.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/api/event", nil))
		})
		wg.Go(func() {
			<-start
			for i := int64(1); i <= total; i++ {
				if i == total-tail+1 {
					<-joined
				}
				emitted.Store(i)
				a.OnEvent(server.Registered{Registration: &server.Registration{Endpoint: "ep", Lifetime: time.Duration(i) * time.Second}})
			}
		})
		close(start)
		var first, last int64
		for last != total {
			select {
			case frame := <-w.frames:
				var reg registrationJSON
				_, data, _ := bytes.Cut(frame, []byte("data: "))
				if err := json.Unmarshal(data, &reg); err != nil {
					t.Fatalf("frame %q: %v", frame, err)
				}
				if first == 0 {
					first = reg.Lifetime
				} else if reg.Lifetime != last+1 {
					t.Fatalf("event %d follows %d", reg.Lifetime, last)
				}
				last = reg.Lifetime
			case <-time.After(5 * time.Second):
				t.Fatalf("stream stopped at event %d of %d", last, total)
			}
		}
		cancel()
		wg.Wait()
		// Event floor may have been checked before the subscriber joined.
		if first > floor+1 {
			t.Fatalf("joined after event %d, first event received is %d", floor, first)
		}
		if floor > 0 && floor < total-tail {
			overlapped++
		}
		if n := len(a.hub.subs); n != 0 {
			t.Fatalf("%d subscribers left after disconnect", n)
		}
	}
	t.Logf("%d of 50 subscribers joined while events were being emitted", overlapped)
}

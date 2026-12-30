package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// Events emitted with no /api/event subscriber still reach the event log, and
// both streams carry what happens after a subscriber joins or resumes.
func TestEventsWithoutSubscribers(t *testing.T) {
	const token = "lwm_fanout_synthetic"
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_fanout sha256:%x devices:read", sha256.Sum256([]byte(token)))))
	if err != nil {
		t.Fatal(err)
	}
	api := leshanapi.New(leshanapi.Options{Prefix: "/api"})
	srv, native, executor, dispatcher := newDaemon(server.Config{OnEvent: api.OnEvent}, api, keys)
	t.Cleanup(func() { _ = dispatcher.Close() })
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(func() { _ = executor.Close() })
	mux := http.NewServeMux()
	mux.Handle("/v1/", native)
	mux.Handle("/api/", api)
	h := httptest.NewServer(mux)
	t.Cleanup(h.Close)

	peer := &encodingPeer{"U", &net.UDPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 5683}}
	send := func(m *server.Message) string {
		t.Helper()
		resp, after := srv.HandleUplink(peer, m)
		if after != nil {
			after()
		}
		if resp == nil || resp.Code>>5 != 2 {
			t.Fatalf("%s: %+v", m.Path, resp)
		}
		return "/" + strings.Join(resp.Location, "/")
	}
	// stream returns a function that reads the next event's id and type.
	stream := func(path, last string) (next func() (id, kind string), stop func()) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)
		r, _ := http.NewRequestWithContext(ctx, "GET", h.URL+path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		if last != "" {
			r.Header.Set("Last-Event-ID", last)
		}
		res, err := h.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = res.Body.Close() })
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %s", path, res.Status)
		}
		lines := bufio.NewScanner(res.Body)
		return func() (id, kind string) {
			t.Helper()
			for lines.Scan() {
				if v, ok := strings.CutPrefix(lines.Text(), "id: "); ok {
					id = v
				}
				if v, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
					return id, v
				}
			}
			t.Fatalf("GET %s: stream ended: %v", path, lines.Err())
			return "", ""
		}, cancel
	}
	expect := func(next func() (string, string), want ...string) (last string) {
		t.Helper()
		for _, w := range want {
			id, kind := next()
			if kind != w {
				t.Fatalf("got event %s %q, want %q", id, kind, w)
			}
			last = id
		}
		return last
	}
	const created, updated, deleted = "lwm2m.registration.created", "lwm2m.registration.updated", "lwm2m.registration.deleted"

	register := &server.Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=live", "lt=60", "lwm2m=1.1"}, Payload: []byte("</1/0>,</3/0>")}
	path := send(register)
	send(&server.Message{Code: codes.POST, Path: path})
	v1, stopV1 := stream("/v1/events?type=lwm2m.registration.*", "")
	last := expect(v1, created, updated)
	stopV1()

	leshan, stopLeshan := stream("/api/event", "")
	send(&server.Message{Code: codes.POST, Path: path})
	expect(leshan, "UPDATED")
	stopLeshan()

	send(&server.Message{Code: codes.DELETE, Path: path})
	v1, _ = stream("/v1/events?type=lwm2m.registration.*", last)
	expect(v1, updated, deleted)
	path = send(register)
	expect(v1, created)

	leshan, _ = stream("/api/event", "")
	send(&server.Message{Code: codes.DELETE, Path: path})
	expect(leshan, "DEREGISTRATION")
	expect(v1, deleted)
}

// discardStream is an /api/event client that reads at full speed.
type discardStream struct {
	header http.Header
	once   sync.Once
	joined chan struct{}
}

func (w *discardStream) Header() http.Header         { return w.header }
func (w *discardStream) WriteHeader(int)             {}
func (w *discardStream) Write(b []byte) (int, error) { return len(b), nil }
func (w *discardStream) Flush()                      { w.once.Do(func() { close(w.joined) }) }

// BenchmarkEventAppend appends a registration event to the in-memory log and
// hands it to the /api/event hub, as the daemon does.
func BenchmarkEventAppend(b *testing.B) {
	for _, subscribers := range []int{0, 1} {
		b.Run(fmt.Sprintf("subscribers=%d", subscribers), func(b *testing.B) {
			api := leshanapi.New(leshanapi.Options{Heartbeat: time.Hour})
			ctx, cancel := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			for range subscribers {
				w := &discardStream{header: http.Header{}, joined: make(chan struct{})}
				wg.Go(func() { api.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/api/event", nil)) })
				<-w.joined
			}
			events := &memory.Events{MaxEvents: 1000}
			var e server.Event = server.Registered{Registration: encodingRegistration()}
			b.ReportAllocs()
			for b.Loop() {
				registrationEvent(events, e)
				api.OnEvent(e)
			}
			cancel()
			wg.Wait()
		})
	}
}

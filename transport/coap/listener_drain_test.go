package coap_test

import (
 "context"
 "testing"
 "time"

 "github.com/fiumaralabs/lwm2m/internal/dtlscoap"
 "github.com/fiumaralabs/lwm2m/server"
 "github.com/fiumaralabs/lwm2m/testclient"
 "github.com/fiumaralabs/lwm2m/transport/coap"
 "github.com/plgd-dev/go-coap/v3/mux"
)

func TestDTLSCloseDrainsHandler(t *testing.T) {
 s := server.New(server.Config{})
 defer s.Close()
 key := []byte("0123456789abcdef")
 if err := s.Security().Put(server.SecurityInfo{Endpoint:"device", PSKIdentity:"id", PSKKey:key}); err != nil { t.Fatal(err) }
 b := coap.New(s)
 entered, release := make(chan struct{}), make(chan struct{})
 defer close(release)
 if err := b.MountDTLS("/blocked", mux.HandlerFunc(func(mux.ResponseWriter, *mux.Message) { close(entered); <-release })); err != nil { t.Fatal(err) }
 addr, err := b.ListenDTLS("127.0.0.1:0", coap.DTLSConfig{})
 if err != nil { t.Fatal(err) }
 c, err := dtlscoap.Dial(addr.String(), testclient.PSKConfig("id", key))
 if err != nil { t.Fatal(err) }
 defer c.Close()
 ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
 defer cancel()
 go func() { r, err := c.Get(ctx, "/blocked"); if err == nil { c.ReleaseMessage(r) } }()
 select { case <-entered: case <-ctx.Done(): t.Fatal("handler did not start") }
 done := make(chan error, 1)
 go func(){ done <- b.Close() }()
 select { case err := <-done: t.Fatalf("Close returned with handler in flight: %v", err); case <-time.After(100*time.Millisecond): }
 // The deferred release is replaced here so that Close can finish.
 release <- struct{}{}
 select { case err := <-done: if err != nil { t.Fatal(err) }; case <-ctx.Done(): t.Fatal("Close did not drain") }
}

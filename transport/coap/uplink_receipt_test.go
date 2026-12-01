package coap_test

import (
	"context"
	"errors"
	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"sync/atomic"
	"testing"
	"time"
)

type retryReceiptStore struct {
	*server.MemoryStore
	calls    atomic.Int32
	receipts atomic.Int32
}

func (s *retryReceiptStore) RecordUplink(_ *server.Registration, _ server.Peer, _ *server.Message, _ string, _ time.Time) (bool, error) {
	if s.calls.Add(1) == 1 {
		return false, errors.New("synthetic disk failure")
	}
	s.receipts.Add(1)
	return true, nil
}
func TestReceiptMessageFromCoAPPreservesMID(t *testing.T) {
	m, err := coap.MessageFromCoAP(message.Message{Code: codes.Content, MessageID: 777})
	if err != nil || m.MessageID == nil || *m.MessageID != 777 {
		t.Fatalf("MID: %+v %v", m, err)
	}
}

func TestNotifyWaitsForDurableReceiptBeforeACK(t *testing.T) {
	st := &retryReceiptStore{MemoryStore: server.NewMemoryStore()}
	srv := server.New(server.Config{Store: st})
	defer srv.Close()
	key := []byte("0123456789abcdef")
	if err := srv.Security().Put(server.SecurityInfo{Endpoint: "e", PSKIdentity: "id", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	b := coap.New(srv)
	defer b.Close()
	addr, err := b.ListenDTLS("127.0.0.1:0", coap.DTLSConfig{})
	if err != nil {
		t.Fatal(err)
	}
	c := testclient.New(testclient.Config{Endpoint: "e"})
	defer c.Close()
	p := lwm2m.MustParsePath("/3/0/0")
	c.Set(p, lwm2m.String("value"))
	if err := c.DialDTLS(addr.String(), testclient.PSKConfig("id", key)...); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := c.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Observe(ctx, "e", p, server.ObserveOptions{}); err != nil {
		t.Fatal(err)
	}
	if st.calls.Load() != 0 {
		t.Fatal("initial Observe response accounted as Notify")
	}
	req, _ := c.LastRequest()
	if result, err := c.Notify(ctx, req.Token); err != nil || result != testclient.NotifyAcked {
		t.Fatalf("Notify: %v %v", result, err)
	}
	if st.receipts.Load() != 1 {
		t.Fatalf("ACK without receipt: calls=%d receipts=%d", st.calls.Load(), st.receipts.Load())
	}
}

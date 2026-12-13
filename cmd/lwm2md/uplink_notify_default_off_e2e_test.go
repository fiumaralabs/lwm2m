package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func waitNotifyCompletion(t *testing.T, ctx context.Context, completed <-chan server.UplinkCompletion, mid uint16, outcome string) {
	t.Helper()
	select {
	case e := <-completed:
		if e.MessageID == nil || *e.MessageID != mid || e.Outcome != outcome {
			t.Fatalf("completion = %+v, want mid=%d outcome=%s", e, mid, outcome)
		}
	case <-ctx.Done():
		t.Fatalf("waiting for notification completion mid=%d: %v", mid, ctx.Err())
	}
}

func TestNotifyDTLSReceiptsDefaultOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	// Initialize the receipt schema without enabling the hook in the daemon.
	receipts, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	receipts.Close()
	hook, err := buildAdmissionHook(admissionSettings{}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if hook != nil {
		t.Fatal("default admission hook enabled")
	}
	srv, _, executor, dispatcher := newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{}), apiv1.Keys{}, true, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	key := []byte("0123456789abcdef")
	if err := srv.Security().Put(server.SecurityInfo{Endpoint: "sender", PSKIdentity: "sender-id", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	binding := coap.New(srv)
	defer binding.Close()
	addr, err := binding.ListenDTLS("127.0.0.1:0", coap.DTLSConfig{})
	if err != nil {
		t.Fatal(err)
	}
	c := testclient.New(testclient.Config{Endpoint: "sender", DisableBlockwise: true})
	defer c.Close()
	p := lwm2m.MustParsePath("/3/0/0")
	c.Set(p, lwm2m.String("initial"))
	if err := c.DialDTLS(addr.String(), testclient.PSKConfig("sender-id", key)...); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if res, err := c.Register(ctx); err != nil || res.Code != codes.Created {
		t.Fatalf("register: %+v %v", res, err)
	}
	if _, _, err := srv.Observe(ctx, "sender", p, server.ObserveOptions{}); err != nil {
		t.Fatal(err)
	}
	req, ok := c.LastRequest()
	if !ok || req.Observe == nil {
		t.Fatal("missing observe request")
	}
	completed := make(chan server.UplinkCompletion, 8)
	srv.SetUplinkCompletionHookForTest(func(e server.UplinkCompletion) { completed <- e })
	defer srv.SetUplinkCompletionHookForTest(nil)
	for _, n := range []struct {
		seq  uint32
		mid  uint16
		wait bool
	}{{1000, 62000, true}, {1000, 62000, false}, {1001, 62001, true}} {
		result, err := c.NotifyRawMID(ctx, req.Token, n.seq, n.mid, lwm2m.FormatText, []byte("wire"))
		if err != nil || result != testclient.NotifyAcked {
			t.Fatalf("notify: %v %v", result, err)
		}
		if n.wait {
			waitNotifyCompletion(t, ctx, completed, n.mid, "default_off")
		}
	}
	db, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM admission_uplink_receipts`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("default-off receipts = %d, want 0", count)
	}
}

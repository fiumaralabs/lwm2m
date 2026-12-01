package apiv1

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/bootstrap"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type aclRecorderPeer struct{ recorderPeer }

func (p aclRecorderPeer) Exchange(ctx context.Context, m *server.Message) (*server.Message, error) {
	if m.Code == codes.GET && m.Path == "/" {
		f := lwm2m.FormatLinkFormat
		return &server.Message{Code: codes.Content, Format: &f, Payload: []byte(`</>;lwm2m=1.1,</1/0>;ssid=7`)}, nil
	}
	return p.recorderPeer.Exchange(ctx, m)
}

func TestBootstrapRecorderDiscoveredACLFailure(t *testing.T) {
	configs := bootstrap.NewMemoryConfigStore()
	if err := configs.Put("device", &bootstrap.BootstrapConfig{ACLs: map[uint16]bootstrap.ACLConfig{0: {ObjectID: 3, Owner: 8, ACLs: map[uint16]uint16{7: 1}}}}); err != nil {
		t.Fatal(err)
	}
	store := NewMemoryBootstrapSessionStore()
	done := make(chan bootstrap.Result, 1)
	s := bootstrap.New(bootstrap.Config{Configs: configs, Recorder: NewBootstrapSessionRecorder(store, "tenant"), OnSession: func(r bootstrap.Result) { done <- r }})
	defer s.Close()
	resp, after := s.HandleUplink(aclRecorderPeer{}, &server.Message{Code: codes.POST, Path: "/bs", Query: []string{"ep=device"}})
	if resp.Code != codes.Changed {
		t.Fatalf("uplink: %v", resp.Code)
	}
	after()
	select {
	case r := <-done:
		if r.Err == nil || !strings.Contains(r.Err.Error(), "BS-26") {
			t.Fatalf("result: %v", r.Err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("session timed out")
	}
	records, _, err := store.ListForDevice("tenant", "device", "", 10)
	if err != nil || len(records) != 1 {
		t.Fatalf("records=%+v err=%v", records, err)
	}
	if records[0].Status != "failed" || string(records[0].Error) != `{"code":"acl_unknown_server"}` {
		t.Fatalf("record: %+v error=%s", records[0], records[0].Error)
	}
}

func TestBootstrapSessionRecorderRedactsAndPreservesStepOrder(t *testing.T) {
	store := NewMemoryBootstrapSessionStore()
	record := NewBootstrapSessionRecorder(store, "tenant")
	now := time.Now().UTC()
	f := lwm2m.FormatTLV
	for _, fail := range []bool{false, true} {
		r := bootstrap.Result{Endpoint: "device", StartedAt: now, EndedAt: now.Add(time.Second), Format: f,
			Query: []string{"secret=private-key"}, Steps: []bootstrap.Step{{Code: codes.PUT, Path: lwm2m.MustParsePath("/0/1"), Format: &f, Result: codes.Changed}, {Code: codes.POST, Path: lwm2m.Root, Result: codes.Changed}}}
		if fail {
			r.Err = errors.New("PSK-super-secret private-key")
		}
		if err := record(r); err != nil {
			t.Fatal(err)
		}
	}
	got, _, err := store.ListForDevice("tenant", "device", "", 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("records=%+v err=%v", got, err)
	}
	if got[0].Status != "failed" || got[1].Status != "succeeded" || got[0].ID == got[1].ID || got[0].ID == "" {
		t.Fatalf("outcomes: %+v", got)
	}
	for _, r := range got {
		if len(r.Steps) != 2 || r.Steps[0].Method != "PUT" || r.Steps[0].Path != "/0/1" || r.Steps[0].Code != "2.04" || r.Steps[1].Path != "/bs" {
			t.Fatalf("steps: %+v", r.Steps)
		}
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "secret") || strings.Contains(string(data), "private-key") {
			t.Fatalf("secret leaked: %s", data)
		}
	}
}

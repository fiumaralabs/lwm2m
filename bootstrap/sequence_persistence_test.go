package bootstrap_test

import (
	"context"
	"net"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/bootstrap"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type sequencePeer struct{}

func (sequencePeer) Identity() server.Identity {
	return server.Identity{Mode: server.ModeNoSec, Addr: "test"}
}
func (sequencePeer) RemoteAddr() net.Addr { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (sequencePeer) Binding() string      { return "U" }
func (sequencePeer) Exchange(_ context.Context, m *server.Message) (*server.Message, error) {
	if m.Code == codes.DELETE {
		return &server.Message{Code: codes.Deleted}, nil
	}
	return &server.Message{Code: codes.Changed}, nil
}

func TestSequenceSQLiteRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "configs.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p := lwm2m.MustParsePath("/1/0/1")
	raw := &bootstrap.BootstrapConfig{Sequence: []bootstrap.SequenceStep{{Kind: bootstrap.SequenceWrite}}, Writes: []bootstrap.Write{{Path: p, Nodes: []lwm2m.Node{lwm2m.ValueNode(p, lwm2m.Integer(60))}}}}
	if err := db.BootstrapConfigs().Put("raw", raw); err == nil {
		t.Fatal("ordered raw writes must not be silently discarded")
	}
	cases := map[string][]bootstrap.SequenceStep{
		"legacy":  nil,
		"finish":  {},
		"ordered": {{Kind: bootstrap.SequenceDelete, Path: "/1"}},
	}
	for ep, steps := range cases {
		if err := db.BootstrapConfigs().Put(ep, &bootstrap.BootstrapConfig{Sequence: steps}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for ep, want := range cases {
		got, ok, err := db.BootstrapConfigs().GetWithError(ep)
		if err != nil || !ok {
			t.Fatalf("%s: %v, %v", ep, ok, err)
		}
		if !reflect.DeepEqual(got.Sequence, want) {
			t.Errorf("%s: sequence = %#v, want %#v", ep, got.Sequence, want)
		}
	}
	results := make(chan bootstrap.Result, 1)
	s := bootstrap.New(bootstrap.Config{Configs: db.BootstrapConfigs(), OnSession: func(r bootstrap.Result) { results <- r }})
	defer s.Close()
	for _, ep := range []string{"finish", "ordered"} {
		response, after := s.HandleUplink(sequencePeer{}, &server.Message{Code: codes.POST, Path: "/bs", Query: []string{"ep=" + ep}})
		if response.Code != codes.Changed {
			t.Fatalf("%s: request = %v", ep, response.Code)
		}
		after()
		select {
		case result := <-results:
			if result.Err != nil {
				t.Fatal(result.Err)
			}
			want := 1
			if ep == "ordered" {
				want = 2
			}
			if len(result.Steps) != want || (ep == "ordered" && (result.Steps[0].Code != codes.DELETE || result.Steps[0].Path.String() != "/1")) || result.Steps[want-1].Code != codes.POST {
				t.Fatalf("%s: steps = %+v", ep, result.Steps)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("session timed out")
		}
	}
}

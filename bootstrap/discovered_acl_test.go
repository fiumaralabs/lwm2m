package bootstrap

import (
	"context"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/codec"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestDiscoveredACLAccounts(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		owner, ssid   uint16
		wantErr       bool
	}{
		{"known", "1.1", 7, 7, false},
		{"read fallback", "1.1", 7, 7, false},
		{"unknown owner", "1.1", 8, 7, true},
		{"unknown ACL", "1.1", 7, 8, true},
		{"legacy", "1.0", 8, 8, false},
		{"not found", "1.0", 8, 8, false},
		{"other failure", "error", 8, 8, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemoryConfigStore()
			cfg := &BootstrapConfig{DiscoverAfterWrites: true, ACLs: map[uint16]ACLConfig{0: {ObjectID: 3, ObjectInstanceID: 0, Owner: tc.owner, ACLs: map[uint16]uint16{tc.ssid: 1}}}}
			if err := store.Put("ep", cfg); err != nil {
				t.Fatal(err)
			}
			s, results := fakeBS(t, Config{Configs: store})
			peer := &fakePeer{id: nosec(), fn: func(_ context.Context, _ int, m *server.Message) (*server.Message, error) {
				if m.Code == codes.GET && m.Path == "/" {
					if tc.name == "not found" {
						return &server.Message{Code: codes.NotFound}, nil
					}
					if tc.name == "other failure" {
						return &server.Message{Code: codes.InternalServerError}, nil
					}
					if tc.version == "1.0" {
						return &server.Message{Code: codes.MethodNotAllowed}, nil
					}
					f := lwm2m.FormatLinkFormat
					links := `,</1/0>;ssid=7`
					if tc.name == "read fallback" {
						links = `,</1/0>`
					}
					return &server.Message{Code: codes.Content, Format: &f, Payload: []byte(`</>;lwm2m=` + tc.version + links)}, nil
				}
				if m.Code == codes.GET && m.Path == "/1/0" {
					f := lwm2m.FormatTLV
					cd, _ := codec.For(f)
					body, err := cd.Encode(lwm2m.NewPath(1, 0), []lwm2m.Node{lwm2m.ValueNode(lwm2m.NewPath(1, 0, 0), lwm2m.Integer(7))})
					if err != nil {
						return nil, err
					}
					return &server.Message{Code: codes.Content, Format: &f, Payload: body}, nil
				}
				return answer(m), nil
			}}
			start(t, s, peer, "ep")
			r := wait(t, results)
			if tc.wantErr && (r.Err == nil || !strings.Contains(r.Err.Error(), "BS-26")) {
				t.Fatalf("got %v, want BS-26", r.Err)
			}
			if !tc.wantErr && r.Err != nil {
				t.Fatalf("unexpected error: %v", r.Err)
			}
			if tc.version == "1.0" {
				if len(r.Warnings) != 1 || r.Warnings[0] != WarningACLValidationSkipped {
					t.Fatalf("missing warning: %v", r.Warnings)
				}
			} else if len(r.Warnings) != 0 {
				t.Fatalf("unexpected warnings: %v", r.Warnings)
			}
			if len(r.Steps) == 0 || r.Steps[0].Code != codes.GET {
				t.Fatal("missing bootstrap discover")
			}
			read, wrote, finished := false, false, false
			for _, step := range r.Steps {
				wrote = wrote || (step.Code == codes.PUT && step.Path.Object() == 2)
				finished = finished || step.Code == codes.POST
				if step.Code == codes.GET && step.Path == lwm2m.NewPath(1, 0) {
					read = true
				}
				if tc.wantErr && (step.Code == codes.PUT || step.Code == codes.POST) {
					t.Fatalf("mutation after failed ACL validation: %+v", step)
				}
				if tc.version == "1.0" && step.Code == codes.GET && step.Path != lwm2m.Root {
					t.Fatalf("Bootstrap-Read sent to 1.0 client: %+v", step)
				}
			}
			if tc.name == "read fallback" && !read {
				t.Fatal("missing Bootstrap-Read")
			}
			if !tc.wantErr && (!wrote || !finished) {
				t.Fatalf("missing ACL write or finish: %+v", r.Steps)
			}
		})
	}
}

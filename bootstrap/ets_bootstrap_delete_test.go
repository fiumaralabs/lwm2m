package bootstrap

import (
	"errors"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSBootstrapDelete checks the ETS 1.1-int-4 server exchange over UDP NoSec.
func TestETSBootstrapDelete(t *testing.T) {
	const ep = "ets-int-4"
	h := newHarness(t)
	cfg := c1("coap://server.example.com:5683", "int4-id", "int4-key")
	cfg.Sequence = []SequenceStep{
		{Kind: SequenceDiscover}, {Kind: SequenceWrite},
		{Kind: SequenceDiscover}, {Kind: SequenceRead, Path: "/1"},
		{Kind: SequenceDelete, Path: "/0"}, {Kind: SequenceDelete, Path: "/1"},
		{Kind: SequenceDiscover}, {Kind: SequenceRead, Path: "/1"},
		{Kind: SequenceWrite},
	}
	h.put(ep, cfg)
	c := h.client(ep, testclient.Config{Version: "1.1"})

	fin, result := h.bootstrap(c, c.BootstrapQuery(nil))
	if fin != codes.Changed || result.Err != nil || result.Endpoint != ep {
		t.Fatalf("finish %v, result %+v", fin, result)
	}
	if got, want := methods(c.Requests()), "GET /, PUT /0/0, PUT /1/0, GET /, GET /1, DELETE /0, DELETE /1, GET /, GET /1, PUT /0/0, PUT /1/0, POST /bs"; got != want {
		t.Fatalf("requests %q, want %q", got, want)
	}
	wantResults := []codes.Code{codes.Content, codes.Changed, codes.Changed, codes.Content, codes.Content, codes.Deleted, codes.Deleted, codes.Content, codes.Content, codes.Changed, codes.Changed, codes.Changed}
	if len(result.Steps) != len(wantResults) {
		t.Fatalf("steps %+v", result.Steps)
	}
	for i, want := range wantResults {
		if result.Steps[i].Result != want {
			t.Errorf("step %d: got %v, want %v", i, result.Steps[i].Result, want)
		}
	}
	for _, i := range []int{0, 3, 7} {
		if result.Steps[i].Format == nil || *result.Steps[i].Format != lwm2m.FormatLinkFormat {
			t.Errorf("discover %d missing link-format Accept", i)
		}
	}
	if nodes, ok := result.Reads["/1"]; !ok || len(nodes) != 0 {
		t.Errorf("post-delete read = %v, present %v; want empty object", nodes, ok)
	}
}

func TestSequencePackRefused(t *testing.T) {
	cfg := c1("coap://server.example.com:5683", "id", "key")
	cfg.Sequence = []SequenceStep{{Kind: SequenceWrite}}
	_, writes := cfg.plan(nil, true)
	if cfg.packable(writes) == "" {
		t.Fatal("an ordered session cannot be represented as a bootstrap pack")
	}
}

func TestSequenceValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  BootstrapConfig
	}{
		{"unknown", BootstrapConfig{Sequence: []SequenceStep{{Kind: "bogus"}}}},
		{"delete resource", BootstrapConfig{Sequence: []SequenceStep{{Kind: SequenceDelete, Path: "/1/0/1"}}}},
		{"read security", BootstrapConfig{Sequence: []SequenceStep{{Kind: SequenceRead, Path: "/0"}}}},
		{"write path", BootstrapConfig{Sequence: []SequenceStep{{Kind: SequenceWrite, Path: "/1"}}}},
		{"legacy read", BootstrapConfig{Read: []string{"/1"}, Sequence: []SequenceStep{{Kind: SequenceWrite}}}},
		{"auto id", BootstrapConfig{AutoIDForSecurityObject: true, Sequence: []SequenceStep{{Kind: SequenceWrite}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Validate(); !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("Validate = %v", err)
			}
		})
	}
}

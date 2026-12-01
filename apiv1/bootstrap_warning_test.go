package apiv1

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/bootstrap"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type unsupportedDiscoverPeer struct{ recorderPeer }

func (p unsupportedDiscoverPeer) Exchange(ctx context.Context, m *server.Message) (*server.Message, error) {
	if m.Code == codes.GET && m.Path == "/" {
		return &server.Message{Code: codes.MethodNotAllowed}, nil
	}
	return p.recorderPeer.Exchange(ctx, m)
}

func TestBootstrapLegacyWarningInSessionsAPI(t *testing.T) {
	sessions := NewMemoryBootstrapSessionStore()
	h := New(Options{Keys: deviceKeys(), BootstrapSessions: sessions})
	if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"pump"}`); w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	configs := bootstrap.NewMemoryConfigStore()
	if err := configs.Put("pump", &bootstrap.BootstrapConfig{ACLs: map[uint16]bootstrap.ACLConfig{0: {ObjectID: 3, Owner: 8, ACLs: map[uint16]uint16{8: 1}}}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan bootstrap.Result, 1)
	bs := bootstrap.New(bootstrap.Config{Configs: configs, Recorder: NewBootstrapSessionRecorder(sessions, "default"), OnSession: func(r bootstrap.Result) { done <- r }})
	defer bs.Close()
	resp, after := bs.HandleUplink(unsupportedDiscoverPeer{}, &server.Message{Code: codes.POST, Path: "/bs", Query: []string{"ep=pump"}})
	if resp.Code != codes.Changed {
		t.Fatal(resp.Code)
	}
	after()
	select {
	case r := <-done:
		if r.Err != nil {
			t.Fatal(r.Err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
	w := deviceRequest(h, "GET", "/v1/devices/pump/bootstrap/sessions", "")
	var page struct {
		Items []BootstrapSession `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != 200 || len(page.Items) != 1 {
		t.Fatalf("response %d %s: %v", w.Code, w.Body.String(), err)
	}
	got := page.Items[0]
	if got.Status != "succeeded" || len(got.Warnings) != 1 || got.Warnings[0] != "acl_validation_skipped" {
		t.Fatalf("unexpected session: %+v", got)
	}
}

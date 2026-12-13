package main

import (
	"context"
	"fmt"
	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"net"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type receiptPeer struct{ id server.Identity }

func openReceiptRunForTest(t *testing.T, hook *admissionHook) {
	t.Helper()
	if _, err := hook.bindings.OpenRun(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (p receiptPeer) Identity() server.Identity { return p.id }
func (p receiptPeer) Binding() string           { return "U" }
func (p receiptPeer) RemoteAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1234}
}
func (p receiptPeer) Exchange(context.Context, *server.Message) (*server.Message, error) {
	return nil, nil
}

type revokedReceiptPeer struct{ receiptPeer }

func (revokedReceiptPeer) Guard(func() error) error { return server.ErrPeerRevoked }

func TestAdmissionUplinkRevokedPeerNotFailOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	_, err = st.RecordUplink(&server.Registration{Endpoint: "e", Identity: id}, revokedReceiptPeer{receiptPeer{id: id}}, &server.Message{}, "send", time.Now())
	if err != server.ErrPeerRevoked {
		t.Fatalf("revocation must not fail open: %v", err)
	}
}

func TestAdmissionSendReceiptFailureRejects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id})
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	reg, _ := st.ByID("r")
	metric := func() uint64 {
		t.Helper()
		w := httptest.NewRecorder()
		obs.New(nil, nil, true, &obs.Process).ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		for _, line := range strings.Split(w.Body.String(), "\n") {
			var value uint64
			if n, _ := fmt.Sscanf(line, "lwm2m_admission_receipt_persist_failures_total %d", &value); n == 1 {
				return value
			}
		}
		t.Fatal("missing persistence failure metric")
		return 0
	}
	before := metric()
	hook.Close()
	fresh, err := st.RecordUplink(reg, receiptPeer{id: id}, &server.Message{}, "send", time.Now())
	if err == nil || fresh {
		t.Fatalf("storage failure must reject Send: fresh=%v err=%v", fresh, err)
	}
	if got := metric(); got != before+1 {
		t.Fatalf("failure counter = %d, want %d", got, before+1)
	}
}

func TestUplinkDetailedOutcomes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	defer hook.Close()
	openReceiptRunForTest(t, hook)
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	reg := &server.Registration{Endpoint: "e", Identity: id}
	identity, err := admissionIdentity("e", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := hook.bindings.GrandfatherIdentities(context.Background(), "default", []string{identity}); err != nil {
		t.Fatal(err)
	}
	mid := uint16(8)
	msg := &server.Message{MessageID: &mid}
	for _, want := range []string{"recorded", "duplicate"} {
		_, err, got := st.ProcessUplinkDetailed(reg, receiptPeer{id: id}, msg, "send", time.Now(), func() error { return nil })
		if err != nil || got != want {
			t.Fatalf("got %s, %v; want %s", got, err, want)
		}
	}
	_, err, got := st.ProcessUplinkDetailed(reg, receiptPeer{}, msg, "send", time.Now(), func() error { return nil })
	if err != nil || got != "skipped" {
		t.Fatalf("got %s, %v", got, err)
	}
	hook.Close()
	mid++
	_, err, got = st.ProcessUplinkDetailed(reg, receiptPeer{id: id}, msg, "send", time.Now(), func() error { return nil })
	if err == nil || got != "error" {
		t.Fatalf("got %s, %v", got, err)
	}
}

func TestAdmissionUplinkReceiptWiring(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id})
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	recorder, ok := any(st).(server.UplinkRecorder)
	if !ok {
		t.Fatal("admission store does not record uplinks")
	}
	reg, _ := st.ByID("r")
	mid := uint16(0)
	peer := receiptPeer{id: id}
	fresh, err := recorder.RecordUplink(reg, peer, &server.Message{MessageID: &mid}, "send", time.Now())
	if err != nil || !fresh {
		t.Fatalf("receipt: %v %v", fresh, err)
	}
	fresh, err = recorder.RecordUplink(reg, peer, &server.Message{MessageID: &mid}, "send", time.Now())
	if err != nil || fresh {
		t.Fatalf("duplicate: %v %v", fresh, err)
	}
	disabled, err := buildAdmissionHook(admissionSettings{}, "memory")
	if err != nil || disabled != nil {
		t.Fatalf("disabled: %v %v", disabled, err)
	}
	if _, ok := any(devices.Registrations()).(server.UplinkRecorder); ok {
		t.Fatal("disabled store records receipts")
	}
}

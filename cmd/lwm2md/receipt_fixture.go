//go:build fixture

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

type fixtureMessage struct {
	Event string `json:"event"`
	Coaps string `json:"coaps,omitempty"`
	HTTP  string `json:"http,omitempty"`
	ID    string `json:"id,omitempty"`
}
type fixtureRegistrations struct {
	*admittingRegistrations
	once    sync.Once
	release chan struct{}
	at      time.Time
}

func (s *fixtureRegistrations) ProcessUplink(reg *server.Registration, peer server.Peer, m *server.Message, op string, at time.Time, effect func() error) (bool, error) {
	fresh, err, _ := s.ProcessUplinkDetailed(reg, peer, m, op, at, effect)
	return fresh, err
}

func (s *fixtureRegistrations) ProcessUplinkDetailed(reg *server.Registration, peer server.Peer, m *server.Message, op string, at time.Time, effect func() error) (bool, error, string) {
	return s.ProcessUplinkKeyed(reg, peer, m, op, at, func(string) error { return effect() })
}

func (s *fixtureRegistrations) ProcessUplinkKeyed(reg *server.Registration, peer server.Peer, m *server.Message, op string, at time.Time, effect func(string) error) (bool, error, string) {
	if op != "send" || m.MessageID == nil {
		return s.admittingRegistrations.ProcessUplinkKeyed(reg, peer, m, op, at, effect)
	}
	if !s.at.IsZero() {
		at = s.at
	}
	var failed error
	first := false
	s.once.Do(func() {
		first = true
		id, err := admissionIdentity(reg.Endpoint, peer.Identity())
		if err != nil {
			failed = err
			return
		}
		addr := ""
		if peer.RemoteAddr() != nil {
			addr = peer.RemoteAddr().Network() + ":" + peer.RemoteAddr().String()
		}
		exchange := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", peer.Binding(), addr, *m.MessageID))))
		if err = s.hook.bindings.AdvanceReceiptRun(context.Background(), at.Add(-time.Second)); err != nil {
			failed = err
			return
		}
		if _, err = s.hook.bindings.RecordUplink(context.Background(), "default", id, exchange, op, at.Add(-time.Second)); err != nil {
			failed = err
			return
		}
		rows, err := s.hook.bindings.ListUplinkReceipts(context.Background(), "default", 0, 1000)
		if err != nil || len(rows) == 0 {
			failed = fmt.Errorf("seeded receipt: %v", err)
			return
		}
		fixturePrint(fixtureMessage{Event: "seeded", ID: rows[len(rows)-1].ReceiptID})
		<-s.release
	})
	if failed != nil {
		log.Print(failed)
		return false, failed, "error"
	}
	fresh, err, outcome := s.admittingRegistrations.ProcessUplinkKeyed(reg, peer, m, op, at, effect)
	rows, e := s.hook.bindings.ListUplinkReceipts(context.Background(), "default", 0, 1000)
	if first && err == nil && e == nil && len(rows) > 0 {
		fixturePrint(fixtureMessage{Event: "completed", ID: rows[len(rows)-1].ReceiptID})
	}
	return fresh, err, outcome
}
func fixturePrint(m fixtureMessage) { _ = json.NewEncoder(os.Stdout).Encode(m) }
func init() {
	if os.Getenv("LWM2M_RECEIPT_FIXTURE") == "1" {
		if err := runReceiptFixture(); err != nil {
			log.Print(err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}
func runReceiptFixture() error {
	dir, err := os.MkdirTemp("", "receipt-fixture-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "devices.db")
	devices, err := sqlite.Open(path)
	if err != nil {
		return err
	}
	defer devices.Close()
	var fixtureAt time.Time
	if raw := os.Getenv("LWM2M_FIXTURE_TIME"); raw != "" {
		fixtureAt, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return fmt.Errorf("invalid fixture time: %w", err)
		}
	}
	now := time.Now()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "fixture"}
	devices.Registrations().Add(&server.Registration{ID: "restored", Endpoint: "fixture", Version: "1.1", Lifetime: time.Hour, LastUpdate: now, RegisteredAt: now, Identity: id})
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		return err
	}
	defer hook.Close()
	if _, err := hook.bindings.OpenRun(context.Background()); err != nil {
		return err
	}
	// Retain the restored identity's endpoint before the registration wrapper
	// grandfathers identities without endpoint metadata.
	identity, err := admissionIdentity("fixture", id)
	if err != nil {
		return err
	}
	binding := admission.Binding{ExchangeID: "fixture-admission", TenantID: "default", IdentityID: identity, Endpoint: "fixture", DecisionDigest: "fixture"}
	receipt := admission.Receipt{DecisionDigest: "fixture", ExpiresAt: time.Now().Add(time.Hour)}
	if err := hook.bindings.CommitAdmitted(context.Background(), binding, receipt, func(*sql.Tx) error { return nil }); err != nil {
		return err
	}
	regs := &fixtureRegistrations{admittingRegistrations: newAdmittingRegistrations(devices.Registrations(), hook), release: make(chan struct{}), at: fixtureAt}
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin", sha256.Sum256([]byte("lwm_test_fixture")))))
	if err != nil {
		return err
	}
	srv, native, executor, dispatcher := newDaemonWithInfo(server.Config{Store: regs}, leshanapi.New(leshanapi.Options{}), keys, true, apiv1.NewMemoryBootstrapSessionStore(), nil, daemonInfo{}, nil, nil, devices)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	if err = srv.Security().Put(server.SecurityInfo{Endpoint: "fixture", PSKIdentity: "fixture", PSKKey: []byte("0123456789abcdef")}); err != nil {
		return err
	}
	cb := coap.New(srv)
	defer cb.Close()
	addr, err := cb.ListenDTLS("127.0.0.1:0", coap.DTLSConfig{})
	if err != nil {
		return err
	}
	feed := apiv1.New(apiv1.Options{Keys: keys, UplinkReceipts: hook.bindings})
	mux := http.NewServeMux()
	mux.Handle("/v1/uplink-receipts", feed)
	mux.Handle("/", native)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	hs := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer hs.Close()
	go hs.Serve(ln)
	fixturePrint(fixtureMessage{Event: "ready", Coaps: addr.String(), HTTP: ln.Addr().String()})
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() || scanner.Text() != "release" {
		return fmt.Errorf("expected release on stdin")
	}
	close(regs.release)
	for scanner.Scan() {
	}
	return scanner.Err()
}

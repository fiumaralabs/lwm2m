package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/bootstrap"
	_ "github.com/fiumaralabs/lwm2m/codec/all"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type plainPeer struct{}

func (plainPeer) Exchange(context.Context, *server.Message) (*server.Message, error) {
	return nil, errors.New("unexpected request")
}
func (plainPeer) Identity() server.Identity {
	return server.Identity{Mode: server.ModeNoSec, Addr: "127.0.0.1:1"}
}
func (plainPeer) RemoteAddr() net.Addr { return &net.UDPAddr{} }
func (plainPeer) Binding() string      { return "U" }

// A failed credential lookup is not "no credential": an unprotected device is
// refused, and told that it can try again (#1082).
func TestFailedSecurityLookup(t *testing.T) {
	const key = "0123456789abcdef"
	path := filepath.Join(t.TempDir(), "db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sec := db.Security()
	if err := sec.Put(server.SecurityInfo{Endpoint: "dev", PSKIdentity: "id", PSKKey: []byte(key)}); err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{Security: sec})
	defer srv.Close()
	configs := bootstrap.NewMemoryConfigStore()
	id := uint16(1)
	if err := configs.Put("dev", &bootstrap.BootstrapConfig{
		Security: map[uint16]bootstrap.SecurityConfig{0: {URI: "coaps://dm.example.com", SecurityMode: bootstrap.ModePSK, PublicKeyOrID: bootstrap.Bytes("id"), SecretKey: bootstrap.Bytes(key), ServerID: &id}},
		Servers:  map[uint16]bootstrap.ServerConfig{0: {ShortID: 1, Lifetime: 600, Binding: "U"}},
	}); err != nil {
		t.Fatal(err)
	}
	bs := bootstrap.New(bootstrap.Config{Security: sec, Configs: configs})
	defer bs.Close()

	lookups := map[string]func(string) (server.SecurityInfo, bool, error){
		"ByEndpointChecked":    server.CheckedSecurity(sec).ByEndpointChecked,
		"ByPSKIdentityChecked": server.CheckedSecurity(sec).ByPSKIdentityChecked,
	}
	check := func(register, pack codes.Code) {
		t.Helper()
		lf := lwm2m.FormatLinkFormat
		if r, _ := srv.HandleUplink(plainPeer{}, &server.Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=dev", "lt=300", "lwm2m=1.1"}, Format: &lf, Payload: []byte("</3/0>")}); r.Code != register {
			t.Errorf("unprotected Register = %v, want %v", r.Code, register)
		}
		r, _ := bs.HandleUplink(plainPeer{}, &server.Message{Code: codes.GET, Path: "/bspack", Query: []string{"ep=dev"}})
		if r.Code != pack || len(r.Payload) != 0 {
			t.Errorf("unprotected Bootstrap-Pack-Request = %v with %d bytes, want %v and no payload", r.Code, len(r.Payload), pack)
		}
		if err := bs.EnableOSCORE().Put("dev", oscore.Params{MasterSecret: []byte(key), SenderID: []byte("bs"), RecipientID: []byte("dev")}); err == nil {
			t.Error("bootstrap Put accepted the device's PSK as Master Secret")
		} else if strings.Contains(err.Error(), key) {
			t.Errorf("the error has the key: %v", err)
		}
	}
	failed := func() {
		t.Helper()
		for name, lookup := range lookups {
			arg := map[string]string{"ByEndpointChecked": "dev", "ByPSKIdentityChecked": "id"}[name]
			si, ok, err := lookup(arg)
			if ok || si.Endpoint != "" || si.PSKKey != nil || !errors.Is(err, server.ErrRegistrationUnavailable) {
				t.Errorf("%s on a failing store = %v, %v, %v; want ErrRegistrationUnavailable", name, si.Endpoint, ok, err)
			} else if strings.Contains(err.Error(), key) {
				t.Errorf("%s: the error has the key: %v", name, err)
			}
		}
		check(codes.ServiceUnavailable, codes.InternalServerError)
	}

	for name, lookup := range lookups {
		for _, arg := range []string{"missing", ""} {
			if _, ok, err := lookup(arg); ok || err != nil {
				t.Errorf("%s(%q) = %v, %v; want not found without an error", name, arg, ok, err)
			}
		}
	}
	check(codes.BadRequest, codes.BadRequest)

	// A row that cannot be read.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("PRAGMA busy_timeout=5000; UPDATE security SET updated_at=CAST(psk_key AS TEXT)"); err != nil {
		t.Fatal(err)
	}
	failed()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	failed()
}

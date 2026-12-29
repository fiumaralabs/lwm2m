package postgres_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/bootstrap"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

func TestLeshanBootstrapConfigsContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	devices := db.Devices()
	configs := devices.BootstrapConfigs()
	ctx := context.Background()
	if c, ok, err := configs.GetWithError("missing"); c != nil || ok || err != nil {
		t.Fatalf("missing: %v %v %v", c, ok, err)
	}
	if _, ok := configs.Get("missing"); ok {
		t.Fatal("legacy get found missing config")
	}
	if configs.Delete("missing") {
		t.Fatal("deleted missing config")
	}
	first := &bootstrap.BootstrapConfig{ToDelete: []string{"/1"}}
	second := &bootstrap.BootstrapConfig{ToDelete: []string{"/2"}}
	if err := devices.PutBootstrapConfig(ctx, "tenant", "pump", []byte(`{"native":true}`)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []*bootstrap.BootstrapConfig{first, second} {
		if err := configs.Put("pump", want); err != nil {
			t.Fatal(err)
		}
		got, ok, err := configs.GetWithError("pump")
		if err != nil || !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("get: got=%+v ok=%v err=%v", got, ok, err)
		}
		legacy, ok := configs.Get("pump")
		if !ok || !reflect.DeepEqual(legacy, want) {
			t.Fatalf("legacy get: %+v %v", legacy, ok)
		}
	}
	if err := configs.Put(" ", first); !errors.Is(err, bootstrap.ErrInvalidConfig) {
		t.Fatalf("empty endpoint: %v", err)
	}
	if err := configs.Put("pump", &bootstrap.BootstrapConfig{ToDelete: []string{"invalid"}}); !errors.Is(err, bootstrap.ErrInvalidConfig) {
		t.Fatalf("invalid: %v", err)
	}
	if got, ok := configs.Get("pump"); !ok || !reflect.DeepEqual(got, second) {
		t.Fatalf("invalid changed stored config: %+v %v", got, ok)
	}
	if !configs.Delete("pump") || configs.Delete("pump") {
		t.Fatal("delete did not report existing then missing")
	}
	native, ok, err := devices.GetBootstrapConfig(ctx, "tenant", "pump")
	if err != nil || !ok || string(native) != `{"native":true}` {
		t.Fatalf("native isolation: %s %v %v", native, ok, err)
	}
	if err := devices.PutBootstrapConfig(ctx, "/leshan-bootstrap", "broken", []byte(`{"toDelete":42}`)); err != nil {
		t.Fatal(err)
	}
	if c, ok, err := configs.GetWithError("broken"); c != nil || ok || err == nil || !strings.Contains(err.Error(), "bootstrap config decode") {
		t.Fatalf("decode error: %v %v %v", c, ok, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if c, ok, err := configs.GetWithError("pump"); c != nil || ok || err == nil || !strings.Contains(err.Error(), "bootstrap config get") {
		t.Fatalf("storage error: %v %v %v", c, ok, err)
	}
	if _, ok := configs.Get("pump"); ok {
		t.Fatal("legacy get found config after close")
	}
}

package sqlite_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestOperationRequestIDReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ops.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	with := operations.New("t", "dev", "read", json.RawMessage(`{}`), nil, time.Now())
	raw, err := json.Marshal(with)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err = json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	obj["requestId"] = "abc-123"
	raw, _ = json.Marshal(obj)
	if err = json.Unmarshal(raw, &with); err != nil {
		t.Fatal(err)
	}
	old := operations.New("t", "dev", "read", json.RawMessage(`{}`), nil, time.Now())
	for _, op := range []operations.Operation{with, old} {
		if err = db.Operations().Create(ctx, "t", op); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tc := range []struct{ id, want string }{{with.ID, "abc-123"}, {old.ID, ""}} {
		got, err := db.Operations().Get(ctx, "t", tc.id)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err = json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		v, ok := body["requestId"]
		if tc.want == "" && ok || tc.want != "" && v != tc.want {
			t.Errorf("requestId = %v (present %v), want %q", v, ok, tc.want)
		}
	}
}

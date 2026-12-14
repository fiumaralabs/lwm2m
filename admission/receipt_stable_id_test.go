package admission_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
)

func TestReceiptStableID(t *testing.T) {
	for _, memory := range []bool{false, true} {
		name := "sqlite"
		if memory {
			name = "memory"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "db")
			if memory {
				path = ":memory:"
			}
			s, err := admission.OpenSQLiteBindingStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { s.Close() }()
			if err = s.GrandfatherIdentities(ctx, "default", []string{"id"}); err != nil {
				t.Fatal(err)
			}
			at := time.Unix(1700000000, 0).UTC()
			for _, exchange := range []string{"one", "two"} {
				if fresh, err := s.RecordUplink(ctx, "default", "id", exchange, "send", at); err != nil || !fresh {
					t.Fatalf("record: %v %v", fresh, err)
				}
			}
			sum := sha256.Sum256([]byte("lwm_test_secret"))
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read\n", sum)))
			if err != nil {
				t.Fatal(err)
			}
			read := func() []struct {
				ID   string `json:"id"`
				Kind string `json:"kind"`
			} {
				t.Helper()
				h := apiv1.New(apiv1.Options{Keys: keys, UplinkReceipts: s})
				r := httptest.NewRequest("GET", "/v1/uplink-receipts", nil)
				r.Header.Set("Authorization", "Bearer lwm_test_secret")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				var page struct {
					Items []struct {
						ID   string `json:"id"`
						Kind string `json:"kind"`
					} `json:"items"`
				}
				if w.Code != 200 {
					t.Fatalf("status %d: %s", w.Code, w.Body.String())
				}
				if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
					t.Fatal(err)
				}
				return page.Items
			}
			first := read()
			if len(first) != 2 || first[0].ID == "" || first[1].ID == "" || first[0].ID == first[1].ID {
				t.Fatalf("distinct ids: %+v", first)
			}
			if !memory {
				if err = s.Close(); err != nil {
					t.Fatal(err)
				}
				s, err = admission.OpenSQLiteBindingStore(path)
				if err != nil {
					t.Fatal(err)
				}
				reopened := read()
				if len(reopened) != 2 || reopened[0].ID != first[0].ID || reopened[1].ID != first[1].ID {
					t.Fatalf("reopen: %+v", reopened)
				}
			}
			if fresh, err := s.RecordCompletedUplink(ctx, "default", "id", "one", "send", at.Add(time.Second)); err != nil || !fresh {
				t.Fatalf("upgrade: %v %v", fresh, err)
			}
			after := read()
			if len(after) != 2 || after[0].ID != first[1].ID || after[1].ID != first[0].ID || after[1].Kind != "effect_completed" {
				t.Fatalf("upgrade: %+v", after)
			}
			if !memory {
				if err = s.Close(); err != nil {
					t.Fatal(err)
				}
				s, err = admission.OpenSQLiteBindingStore(path)
				if err != nil {
					t.Fatal(err)
				}
				reopened := read()
				if len(reopened) != 2 || reopened[1].ID != first[0].ID {
					t.Fatalf("reopen after upgrade: %+v", reopened)
				}
			}
		})
	}
}

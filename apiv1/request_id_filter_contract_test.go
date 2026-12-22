package apiv1_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestRequestIDListFilters(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			var ops store.Operations
			var audit apiv1.AuditStore
			if backend == "memory" {
				ops = memory.NewOperations()
				audit = &apiv1.MemoryAuditStore{}
			} else {
				db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				ops = db.Operations()
				audit = db.Audit()
			}
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin,devices:read,devices:write", sha256.Sum256([]byte("lwm_test_secret")))))
			if err != nil {
				t.Fatal(err)
			}
			h := apiv1.New(apiv1.Options{Keys: keys, Operations: ops, AuditOptions: apiv1.AuditOptions{Audit: audit}})
			request := func(method, path, body string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer lwm_test_secret")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			if w := request("POST", "/v1/devices", `{"endpoint":"pump","labels":{"env":"prod"}}`); w.Code != 201 {
				t.Fatal(w.Code, w.Body.String())
			}
			for _, spec := range []struct{ tenant, id, rid string }{{"default", "one", "trace-A"}, {"default", "two", "trace-B"}, {"other", "secret", "trace-secret"}, {"default", "three", "trace-A"}} {
				op := operations.New(spec.tenant, "pump", "read", nil, nil, time.Unix(1, 0))
				op.ID = spec.id
				op.RequestID = spec.rid
				if err := ops.Create(context.Background(), spec.tenant, op); err != nil {
					t.Fatal(err)
				}
				if err := audit.Append(spec.tenant, apiv1.AuditEntry{ID: spec.id, RequestID: spec.rid}); err != nil {
					t.Fatal(err)
				}
			}
			for _, path := range []string{"/v1/operations", "/v1/devices/pump/operations", "/v1/audit-log"} {
				t.Run(path, func(t *testing.T) {
					for _, tc := range []struct {
						id    string
						count int
					}{{"trace-A", 2}, {"trace-B", 1}, {"trace-a", 0}, {"missing", 0}, {"trace-secret", 0}} {
						w := request("GET", path+"?requestId="+tc.id, "")
						var page struct {
							Items []struct{ ID, RequestID string }
						}
						err := json.Unmarshal(w.Body.Bytes(), &page)
						if w.Code != 200 || err != nil || len(page.Items) != tc.count {
							t.Errorf("%s: %d %s", tc.id, w.Code, w.Body.String())
							continue
						}
						for _, item := range page.Items {
							if item.RequestID != tc.id {
								t.Errorf("unexpected entry: %+v", item)
							}
						}
					}
					for _, bad := range []string{"", "bad id", strings.Repeat("a", 129)} {
						w := request("GET", path+"?requestId="+url.QueryEscape(bad), "")
						var p struct{ Code string }
						json.Unmarshal(w.Body.Bytes(), &p)
						if w.Code != 400 || p.Code != "invalid_request" {
							t.Errorf("invalid %q: %d %s", bad, w.Code, w.Body.String())
						}
					}
					w := request("GET", path+"?requestId=trace-A&limit=1", "")
					var page struct {
						Next string `json:"nextCursor"`
					}
					json.Unmarshal(w.Body.Bytes(), &page)
					if w.Code != 200 || page.Next == "" {
						t.Fatalf("cursor: %d %s", w.Code, w.Body.String())
					}
					w = request("GET", path+"?requestId=trace-A&limit=1&cursor="+url.QueryEscape(page.Next), "")
					var second struct{ Items []struct{ RequestID string } }
					if err := json.Unmarshal(w.Body.Bytes(), &second); w.Code != 200 || err != nil || len(second.Items) != 1 || second.Items[0].RequestID != "trace-A" {
						t.Errorf("next page: %d %s", w.Code, w.Body.String())
					}
					w = request("GET", path+"?requestId=trace-B&limit=1&cursor="+url.QueryEscape(page.Next), "")
					if w.Code != 400 {
						t.Errorf("cursor accepted different filter: %d %s", w.Code, w.Body.String())
					}
					w = request("GET", path+"?requestId=trace-A&requestId=trace-B", "")
					if w.Code != 400 {
						t.Errorf("repeated requestId: %d %s", w.Code, w.Body.String())
					}
					if path == "/v1/operations" {
						w = request("GET", path+"?selector=env%3Dprod&requestId=trace-A&limit=1", "")
						page.Next = ""
						json.Unmarshal(w.Body.Bytes(), &page)
						if w.Code != 200 || page.Next == "" {
							t.Fatalf("selector cursor: %d %s", w.Code, w.Body.String())
						}
						w = request("GET", path+"?selector=env%3Dprod&requestId=trace-B&limit=1&cursor="+url.QueryEscape(page.Next), "")
						if w.Code != 400 {
							t.Errorf("selector cursor accepted different filter: %d %s", w.Code, w.Body.String())
						}
					}
				})
			}
		})
	}
}

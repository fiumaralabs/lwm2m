package obs_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestOperationQueueDepth(t *testing.T) {
	for _, kind := range []string{"memory", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			var st operations.Operations = memory.NewOperations()
			if kind == "sqlite" {
				db, err := sqlite.Open(filepath.Join(t.TempDir(), "queue.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				st = db.Operations()
			}
			srv := server.New(server.Config{})
			defer srv.Close()
			e := operations.NewExecutor(srv, st, operations.ExecutorOptions{})
			defer e.Close()
			h := obs.New(nil, nil, true)
			h.SetQueueDepth(e.QueueDepth)
			check := func(n int) {
				t.Helper()
				w := probe(h, http.MethodGet, "/metrics")
				text := w.Body.String()
				for _, line := range []string{"# TYPE lwm2m_operation_queue_depth gauge\n", fmt.Sprintf("lwm2m_operation_queue_depth %d\n", n)} {
					if !strings.Contains(text, line) {
						t.Errorf("missing %q: %s", line, text)
					}
				}
				if strings.Contains(text, "sleeping-device") || strings.Contains(text, "private-tenant") || strings.Contains(text, "lwm2m_operation_queue_depth{") {
					t.Fatal("identifying label")
				}
			}
			ctx := context.Background()
			var ids []string
			for i := 0; i < 3; i++ {
				o := operations.New("private-tenant", "sleeping-device", "read", []byte(`{"paths":["/3/0/0"]}`), nil, time.Now())
				result, err := e.Submit(ctx, "private-tenant", o)
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, result.ID)
			}
			check(3)
			if _, err := e.Cancel(ctx, "private-tenant", ids[0]); err != nil {
				t.Fatal(err)
			}
			check(2)
			// A claimed operation is sent, so it no longer awaits dispatch.
			if err := st.Update(ctx, "private-tenant", ids[1], operations.Queued, operations.Change{Status: operations.Sent, At: time.Now()}); err != nil {
				t.Fatal(err)
			}
			check(1)
		})
	}
}

func TestOperationQueueDepthScrapeError(t *testing.T) {
	h := obs.New(nil, nil, true)
	h.SetQueueDepth(func(context.Context) (int, error) { return 0, errors.New("private store detail") })
	w := probe(h, http.MethodGet, "/metrics")
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "lwm2m_operation_queue_depth 0") {
		t.Fatalf("scrape error: %d %q", w.Code, w.Body.String())
	}
}

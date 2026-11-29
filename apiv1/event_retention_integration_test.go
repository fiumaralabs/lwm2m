package apiv1_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestEventsSettingsResume(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			var events store.Events
			var settings store.Settings
			if backend == "memory" {
				events = &memory.Events{Clock: func() time.Time { return now }}
				settings = &memory.Settings{}
			} else {
				db, err := sqlite.Open(filepath.Join(t.TempDir(), "events.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				s := db.Events()
				s.Clock = func() time.Time { return now }
				events, settings = s, db.Settings()
			}
			hash := sha256.Sum256([]byte("lwm_test_secret"))
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin,devices:read", hash)))
			if err != nil {
				t.Fatal(err)
			}
			h := apiv1.New(apiv1.Options{Keys: keys, Settings: settings, EventOptions: apiv1.EventOptions{Events: events}})
			appendEvent := func(kind string) store.Event {
				t.Helper()
				event, err := events.Append("default", kind, "a", nil)
				if err != nil {
					t.Fatal(err)
				}
				return event
			}
			old := appendEvent("old")
			appendEvent("old")
			now = now.Add(2 * 24 * time.Hour)
			r := httptest.NewRequest("PATCH", "/v1/settings", strings.NewReader(`{"events":{"retentionDays":1}}`))
			r.Header.Set("Authorization", "Bearer lwm_test_secret")
			r.Header.Set("Content-Type", "application/merge-patch+json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 {
				t.Fatalf("patch: %d %s", w.Code, w.Body)
			}
			kept := appendEvent("kept")
			server := httptest.NewServer(h)
			t.Cleanup(server.Close)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			t.Cleanup(cancel)
			req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/v1/events", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer lwm_test_secret")
			req.Header.Set("Last-Event-ID", old.Sequence)
			res, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = res.Body.Close() })
			if res.StatusCode != 200 {
				t.Fatalf("status: %d", res.StatusCode)
			}
			reader := bufio.NewReader(res.Body)
			frame := func() string {
				t.Helper()
				var out strings.Builder
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						t.Fatal(err)
					}
					out.WriteString(line)
					if line == "\n" {
						return out.String()
					}
				}
			}
			if got := frame(); got != "event: reset\ndata: {}\n\n" {
				t.Fatalf("first frame: %q", got)
			}
			if got := frame(); !strings.Contains(got, "id: "+kept.Sequence+"\nevent: kept\n") {
				t.Fatalf("next frame: %q", got)
			}
		})
	}
}

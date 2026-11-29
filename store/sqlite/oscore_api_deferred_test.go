package sqlite_test

import (
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestOSCOREAPIRemainsUnavailableWithSQLite(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "devices.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := server.New(server.Config{Security: db.Security()})
	defer srv.Close()
	key := sha256.Sum256([]byte("lwm_test_secret"))
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read,devices:write,credentials:write\n", key)))
	if err != nil {
		t.Fatal(err)
	}
	h := apiv1.New(apiv1.Options{Keys: keys, Devices: db, Server: srv})
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer lwm_test_secret")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := call("POST", "/v1/devices", `{"endpoint":"pump"}`); w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	body := `{"oscore":{"masterSecret":"hex:01020304","senderId":"hex:01","recipientId":"hex:02"}}`
	if w := call("PUT", "/v1/devices/pump/credentials", body); w.Code != 501 || !strings.Contains(w.Body.String(), "security_mode_unsupported") {
		t.Fatalf("PUT: %d %s", w.Code, w.Body)
	}
	if w := call("GET", "/v1/devices/pump/credentials", ""); w.Code != 404 {
		t.Fatalf("GET: %d %s", w.Code, w.Body)
	}
}

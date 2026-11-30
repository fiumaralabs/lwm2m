package apiv1_test

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestSQLiteOSCORECredentialAPI(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "devices.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := server.New(server.Config{})
	defer s.Close()
	hash := sha256.Sum256([]byte("lwm_test_secret"))
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin\n", hash)))
	if err != nil {
		t.Fatal(err)
	}
	h := apiv1.New(apiv1.Options{Keys: keys, Server: s, Devices: db, OSCORECredentials: sqlite.OSCORECredentials(db)})
	deviceRequest := func(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer lwm_test_secret")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"a"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	body := `{"oscore":{"masterSecret":"hex:aabbccddeeff0011","senderId":"hex:01","recipientId":"hex:02","masterSalt":"hex:98765432"}}`
	if w := deviceRequest(h, "PUT", "/v1/devices/a/credentials", body); w.Code != 201 {
		t.Fatalf("PUT: %d %s", w.Code, w.Body.String())
	}
	w := deviceRequest(h, "GET", "/v1/devices/a/credentials", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"oscore"`) {
		t.Fatalf("GET: %d %s", w.Code, w.Body.String())
	}
	for _, value := range []string{"masterSecret", "masterSalt", "aabbccddeeff0011", "98765432"} {
		if strings.Contains(w.Body.String(), value) {
			t.Fatalf("GET leaked %s", value)
		}
	}
	mixed := `{"psk":{"identity":"x","key":"hex:000102030405060708090a0b0c0d0e0f"},"oscore":{"masterSecret":"hex:aabbccddeeff0011","senderId":"hex:01","recipientId":"hex:02"}}`
	if w := deviceRequest(h, "PUT", "/v1/devices/a/credentials", mixed); w.Code != 501 {
		t.Fatalf("mixed: %d %s", w.Code, w.Body.String())
	}
	if w := deviceRequest(h, "DELETE", "/v1/devices/a/credentials", ""); w.Code != 204 {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body.String())
	}
	if w := deviceRequest(h, "GET", "/v1/devices/a/credentials", ""); w.Code != 404 {
		t.Fatalf("GET after DELETE: %d", w.Code)
	}
	for _, path := range []string{"/v1/devices/a/events", "/v1/audit-log"} {
		w := deviceRequest(h, "GET", path, "")
		if w.Code != 200 {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
		}
		want := "device.update"
		if strings.HasSuffix(path, "/events") {
			want = "lwm2m.credentials.revoked"
		}
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("GET %s missing %q: %s", path, want, w.Body.String())
		}
		for _, secret := range []string{"aabbccddeeff0011", "98765432", "masterSecret", "masterSalt"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatalf("%s leaked %s", path, secret)
			}
		}
	}
}

func TestSQLiteOSCOREDeleteFailureDoesNotRevoke(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := server.New(server.Config{})
	defer s.Close()
	hash := sha256.Sum256([]byte("lwm_test_secret"))
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin\n", hash)))
	if err != nil {
		t.Fatal(err)
	}
	h := apiv1.New(apiv1.Options{Keys: keys, Server: s, Devices: db, OSCORECredentials: sqlite.OSCORECredentials(db)})
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer lwm_test_secret")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := request("POST", "/v1/devices", `{"endpoint":"a"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request("PUT", "/v1/devices/a/credentials", `{"oscore":{"masterSecret":"hex:aabbccddeeff0011","senderId":"hex:01","recipientId":"hex:02"}}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TRIGGER deny_oscore_delete BEFORE DELETE ON oscore_credentials BEGIN SELECT RAISE(FAIL, 'delete failure'); END`); err != nil {
		t.Fatal(err)
	}
	w := request("DELETE", "/v1/devices/a/credentials", "")
	if w.Code != 500 {
		t.Fatalf("DELETE: got %d, want 500: %s", w.Code, w.Body.String())
	}
	if w = request("GET", "/v1/devices/a/credentials", ""); w.Code != 200 {
		t.Fatalf("credential lost: %d %s", w.Code, w.Body.String())
	}
	if w = request("GET", "/v1/devices/a/events", ""); w.Code != 200 || strings.Contains(w.Body.String(), "lwm2m.credentials.revoked") {
		t.Fatalf("unexpected revocation event: %d %s", w.Code, w.Body.String())
	}
}

package sqlite_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestFirmwareContentContract(t *testing.T) {
	storetest.FirmwareContent(t, func() apiv1.FirmwareStore {
		db, err := sqlite.Open(filepath.Join(t.TempDir(), "firmware.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db.Firmware()
	})
}

func TestFirmwareContentHTTPReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "firmware.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Firmware().Create("default", apiv1.Firmware{ID: "fw", Status: "empty"}); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte("lwm_test_secret"))
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read,firmware:write\n", hash)))
	if err != nil {
		t.Fatal(err)
	}
	call := func(method string, data []byte) *httptest.ResponseRecorder {
		t.Helper()
		h := apiv1.New(apiv1.Options{Keys: keys, Firmware: db.Firmware()})
		r := httptest.NewRequest(method, "/v1/firmware/fw/content", bytes.NewReader(data))
		r.Header.Set("Authorization", "Bearer lwm_test_secret")
		r.Header.Set("Content-Type", "application/octet-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	data := []byte{0, 1, 2, 255}
	if got, want := db.Firmware().FirmwareContentLimit(), apiv1.NewMemoryFirmwareStore().(apiv1.FirmwareContentStore).FirmwareContentLimit(); got != want {
		t.Fatalf("content limit: got %d want %d", got, want)
	}
	if w := call(http.MethodPut, make([]byte, db.Firmware().FirmwareContentLimit()+1)); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized upload: %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodPut, data); w.Code != http.StatusNoContent {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodPut, []byte("replacement")); w.Code != http.StatusConflict {
		t.Fatalf("replacement: %d %s", w.Code, w.Body)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if w := call(http.MethodGet, nil); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatalf("download: %d %x", w.Code, w.Body.Bytes())
	}
}

package leshanapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/fiumaralabs/lwm2m/bootstrap"
)

type bootstrapWithoutLister struct{ BootstrapStore }

func TestBootstrapList(t *testing.T) {
	store := bootstrap.NewMemoryConfigStore()
	handler := NewBootstrap("/custom", store, nil)
	get := func(path string) map[string]json.RawMessage {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
		}
		var result map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result == nil {
			t.Fatalf("invalid object: %s (%v)", w.Body.String(), err)
		}
		return result
	}
	if got := get("/custom/bootstrap"); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
	configs := map[string]*bootstrap.BootstrapConfig{
		"zeta":  {ToDelete: []string{"/0"}},
		"alpha": {ToDelete: []string{"/1"}},
	}
	for ep, config := range configs {
		if err := store.Put(ep, config); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/custom/bootstrap", "/custom/bootstrap/"} {
		got := get(path)
		if len(got) != len(configs) {
			t.Fatalf("%s: %v", path, got)
		}
		for ep, config := range configs {
			want, err := json.Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			var actual, expected any
			if err := json.Unmarshal(got[ep], &actual); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(want, &expected); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actual, expected) {
				t.Errorf("%s: got %s want %s", ep, got[ep], want)
			}
		}
	}
}

func TestMountedBootstrapCollection(t *testing.T) {
	store := bootstrap.NewMemoryConfigStore()
	for _, prefix := range []string{"/api", "/custom"} {
		handler := New(Options{Prefix: prefix, Bootstrap: NewBootstrap(prefix, store, nil)})
		for _, path := range []string{prefix + "/bootstrap", prefix + "/bootstrap/"} {
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, httptest.NewRequest(method, path, nil))
				want := http.StatusMethodNotAllowed
				if method == http.MethodGet {
					want = http.StatusOK
				}
				if w.Code != want {
					t.Errorf("%s %s: got %d want %d", method, path, w.Code, want)
				}
			}
		}
	}
}

func TestBootstrapListUnsupported(t *testing.T) {
	store := bootstrap.NewMemoryConfigStore()
	for _, tc := range []struct {
		method, path string
		store        BootstrapStore
		want         int
	}{
		{http.MethodGet, "/api/bootstrap", bootstrapWithoutLister{store}, http.StatusNotImplemented},
		{http.MethodPost, "/api/bootstrap", store, http.StatusMethodNotAllowed},
		{http.MethodDelete, "/api/bootstrap/", store, http.StatusMethodNotAllowed},
	} {
		w := httptest.NewRecorder()
		NewBootstrap("", tc.store, nil).ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.want {
			t.Errorf("%s %s: got %d want %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
}

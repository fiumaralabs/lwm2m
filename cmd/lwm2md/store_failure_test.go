package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCatchStorePanic(t *testing.T) {
	failure := errors.New("database down")
	if err := catchStorePanic(func() { panic(failure) }); !errors.Is(err, failure) {
		t.Fatalf("store panic = %v", err)
	}
	if err := catchStorePanic(func() {}); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(){
		"runtime error": func() { var m map[string]int; m["x"] = 1 },
		"plain value":   func() { panic("bug") },
		"aborted":       func() { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("panic was swallowed")
				}
			}()
			_ = catchStorePanic(f)
		})
	}
	w := httptest.NewRecorder()
	storeFailureHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(failure) })).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
}

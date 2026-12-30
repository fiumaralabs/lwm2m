package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
}

func TestStoreFailureHandler(t *testing.T) {
	failure := errors.New("database down")
	for _, tc := range []struct {
		name  string
		write func(http.ResponseWriter)
		// status is the complete response wanted; 0 wants a broken transfer.
		status int
	}{
		{"nothing written", func(http.ResponseWriter) {}, http.StatusServiceUnavailable},
		{"headers set", func(w http.ResponseWriter) { w.Header().Set("Content-Length", "5") }, http.StatusServiceUnavailable},
		{"informational status", func(w http.ResponseWriter) { w.WriteHeader(http.StatusEarlyHints) }, http.StatusServiceUnavailable},
		{"status written", func(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) }, 0},
		{"body written", func(w http.ResponseWriter) { _, _ = w.Write([]byte("image")) }, 0},
		{"flushed", func(w http.ResponseWriter) { w.(http.Flusher).Flush() }, 0},
		{"flushed by controller", func(w http.ResponseWriter) { _ = http.NewResponseController(w).Flush() }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(storeFailureHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				tc.write(w)
				panic(failure)
			})))
			defer srv.Close()
			res, err := srv.Client().Get(srv.URL)
			var body []byte
			if err == nil {
				defer res.Body.Close()
				body, err = io.ReadAll(res.Body)
			}
			if tc.status == 0 {
				if err == nil {
					t.Fatalf("client saw a complete response: %d %q", res.StatusCode, body)
				}
				return
			}
			if err != nil || res.StatusCode != tc.status {
				t.Fatalf("response = %+v, %v; want %d", res, err, tc.status)
			}
		})
	}
}

func TestStoreFailureHandlerKeepsStreaming(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(storeFailureHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
			t.Errorf("write deadline: %v", err)
		}
		_, _ = w.Write([]byte("event"))
		w.(http.Flusher).Flush() // leshanapi asserts the interface directly.
		<-release
	})))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.ReadFull(res.Body, make([]byte, 5)); err != nil {
		t.Fatalf("event was not flushed: %v", err)
	}
}

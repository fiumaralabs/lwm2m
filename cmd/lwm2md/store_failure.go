package main

import (
	"errors"
	"log"
	"net/http"
	"runtime"
)

// catchStorePanic runs f and returns the error a store panicked with. Several
// store interfaces have no error result, so their durable implementations
// panic with an error when the database fails; that must not end the daemon.
// Programming errors and http.ErrAbortHandler keep panicking.
func catchStorePanic(f func()) (err error) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		e, ok := p.(error)
		var bug runtime.Error
		if !ok || errors.As(e, &bug) || errors.Is(e, http.ErrAbortHandler) {
			panic(p)
		}
		err = e
	}()
	f()
	return nil
}

// guardedFirmwareOwners reports a failed owner lookup as an error, so the
// firmware file server can refuse the block instead of ending the daemon.
type guardedFirmwareOwners struct{ store any }

func (g guardedFirmwareOwners) FirmwareOwnerChecked(id string) (tenant string, ok bool, err error) {
	owners, supported := g.store.(interface {
		FirmwareOwner(id string) (string, bool)
	})
	if !supported {
		return "", false, nil
	}
	if err := catchStorePanic(func() { tenant, ok = owners.FirmwareOwner(id) }); err != nil {
		log.Printf("firmware delivery owner: %v", err)
		return "", false, err
	}
	return tenant, ok, nil
}

// storeFailureHandler answers 503 when a store panics while serving a request.
// Once the response has started it aborts the connection instead, so the client
// sees a broken transfer rather than a complete one with an error appended.
func storeFailureHandler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &startedWriter{ResponseWriter: w}
		if err := catchStorePanic(func() { h.ServeHTTP(sw, r) }); err != nil {
			log.Printf("store failure: %v", err)
			if sw.started {
				panic(http.ErrAbortHandler)
			}
			http.Error(w, "storage unavailable", http.StatusServiceUnavailable)
		}
	})
}

// startedWriter records whether a final status or any body was written.
type startedWriter struct {
	http.ResponseWriter
	started bool
}

func (w *startedWriter) WriteHeader(status int) {
	if status >= 200 || status == http.StatusSwitchingProtocols { // Other 1xx precede the response.
		w.started = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *startedWriter) Write(b []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(b)
}

func (w *startedWriter) Flush() { _ = w.FlushError() }

func (w *startedWriter) FlushError() error {
	w.started = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *startedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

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

// storeFailureHandler answers 503 when a store panics while serving a request.
func storeFailureHandler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := catchStorePanic(func() { h.ServeHTTP(w, r) }); err != nil {
			log.Printf("store failure: %v", err)
			http.Error(w, "storage unavailable", http.StatusServiceUnavailable)
		}
	})
}

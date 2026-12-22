package apiv1

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type accessStateKey struct{}
type accessState struct{ tenant, requestID string }

type accessWriter struct {
	http.ResponseWriter
	status int
}

func (w *accessWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *accessWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}
func (w *accessWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		id := r.Header.Get("X-Request-Id")
		if len(r.Header.Values("X-Request-Id")) != 1 || !validRequestID(id) {
			id = rand.Text()
		}
		w.Header().Set("X-Request-Id", id)
		state := &accessState{requestID: id}
		r = r.WithContext(context.WithValue(r.Context(), accessStateKey{}, state))
		rw := &accessWriter{ResponseWriter: w}
		defer func() {
			status := rw.status
			if status == 0 {
				status = http.StatusOK
			}
			route := r.URL.Path
			if matched := matchOpenAPIRoute(openAPIGateRoutes, r.URL.EscapedPath()); matched != nil {
				route = strings.Join(matched.segments, "/")
			}
			for _, auth := range r.Header.Values("Authorization") {
				if auth != "" {
					route = strings.ReplaceAll(route, auth, "[redacted]")
				}
				if token, ok := strings.CutPrefix(auth, "Bearer "); ok && token != "" {
					route = strings.ReplaceAll(route, token, "[redacted]")
				}
			}
			args := []any{"request_id", id, "method", r.Method, "route", route, "status", status, "duration_ms", time.Since(started).Milliseconds()}
			if state.tenant != "" {
				args = append(args, "tenant_id", state.tenant)
			}
			slog.Info("http access", args...)
		}()
		next.ServeHTTP(rw, r)
	})
}

func validRequestID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

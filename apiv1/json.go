package apiv1

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// maxJSONBody and bodyReadTimeout limit the bodies that readBody reads.
const maxJSONBody = 1 << 20

var bodyReadTimeout = 30 * time.Second

// readBody reads the whole body of r and puts it back for a later decoder. Call
// it before taking a lock or a database connection, so that a slow client holds
// neither. If it fails it has answered the request, and the server closes the
// connection.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	conn := http.NewResponseController(w)
	srv, _ := r.Context().Value(http.ServerContextKey).(*http.Server)
	limited := srv != nil && srv.ReadTimeout <= 0 // Otherwise the server limits it.
	if limited {
		_ = conn.SetReadDeadline(time.Now().Add(bodyReadTimeout))
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSONBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		WriteProblem(w, 413, "payload_too_large", "Request body exceeds 1 MiB")
		return nil, false
	}
	if err != nil {
		WriteProblem(w, 400, "invalid_json", "Cannot read request body")
		return nil, false
	}
	if limited {
		_ = conn.SetReadDeadline(time.Time{})
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return data, true
}

// DecodeJSON rejects unknown fields and trailing JSON values.
func DecodeJSON(w http.ResponseWriter, r *http.Request, value any) bool {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(value)
	if err == nil {
		var extra any
		if d.Decode(&extra) == io.EOF {
			return true
		}
	}
	code := "invalid_json"
	if err != nil && strings.HasPrefix(err.Error(), "json: unknown field ") {
		code = "unknown_field"
	}
	WriteProblem(w, 400, code, "Expected one JSON value with known fields")
	return false
}

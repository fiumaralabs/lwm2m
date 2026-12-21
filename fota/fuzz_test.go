package fota

import (
	"net/url"
	"strings"
	"testing"
)

func FuzzProtocolOf(f *testing.F) {
	for _, uri := range []string{
		"coap://example.com/p.bin", "coaps://example.com/p.bin",
		"http://example.com/p.bin", "https://example.com/p.bin",
		"coap+tcp://h/x", "COAPS+TCP://h/x", "ftp://x/y", "", "://",
	} {
		f.Add(uri)
	}
	f.Fuzz(func(t *testing.T, uri string) {
		got, err := ProtocolOf(uri)
		u, parseErr := url.Parse(uri)
		var want Protocol
		known := false
		if parseErr == nil {
			switch strings.ToLower(u.Scheme) {
			case "coap":
				want, known = CoAP, true
			case "coaps":
				want, known = CoAPS, true
			case "http":
				want, known = HTTP, true
			case "https":
				want, known = HTTPS, true
			case "coap+tcp":
				want, known = CoAPTCP, true
			case "coaps+tcp":
				want, known = CoAPTLS, true
			}
		}
		// CoAP is zero, so an error is indicated by err, not by got alone.
		if (err == nil) != known || (known && got != want) || (!known && got != 0) {
			t.Fatalf("ProtocolOf(%q) = %v, %v; known=%v want=%v", uri, got, err, known, want)
		}
	})
}

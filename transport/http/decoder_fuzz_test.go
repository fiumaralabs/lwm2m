package http

import (
	"bytes"
	"encoding/base64"
	"mime"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func FuzzDecodeOSCOREHeader(f *testing.F) {
	for _, s := range []string{"AA", "CSU", "", "%%%", "CSU="} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := decodeOSCOREHeader(s)
		if s == "AA" {
			if err != nil || len(got) != 0 {
				t.Fatalf("empty option: %x, %v", got, err)
			}
			return
		}
		want, wantErr := base64.RawURLEncoding.DecodeString(s)
		if (err != nil) != (wantErr != nil) || !bytes.Equal(got, want) {
			t.Fatalf("decode %q: %x, %v; want %x, %v", s, got, err, want, wantErr)
		}
	})
}

func FuzzFromHTTP(f *testing.F) {
	f.Add("AA", "application/oscore", uint8(codes.POST), []byte("payload"))
	f.Add("CSU", "application/oscore; charset=utf-8", uint8(codes.Changed), []byte{0, 1, 2})
	f.Add("%%%", "text/plain", uint8(0), []byte{})
	f.Fuzz(func(t *testing.T, header, ct string, code uint8, body []byte) {
		got, err := fromHTTP(header, ct, codes.Code(code), body)
		option, decodeErr := decodeOSCOREHeader(header)
		mt, _, mediaErr := mime.ParseMediaType(ct)
		valid := decodeErr == nil && mediaErr == nil && mt == oscoreMediaType
		if (err == nil) != valid {
			t.Fatalf("valid=%t, error=%v", valid, err)
		}
		if valid && (got.Code != codes.Code(code) || !bytes.Equal(got.Payload, body) || len(got.Options) != 1 || got.Options[0].ID != oscore.OptionOSCORE || !bytes.Equal(got.Options[0].Value, option)) {
			t.Fatalf("unexpected message: %+v", got)
		}
	})
}

package leshanapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m"
)

func FuzzParseValue(f *testing.F) {
	for _, seed := range []struct{ typ, raw string }{
		{"STRING", `"U"`}, {"CORELINK", `"</3/0>"`},
		{"BOOLEAN", `false`}, {"INTEGER", `"86400"`},
		{"UNSIGNED_INTEGER", `1`}, {"FLOAT", `1.5`},
		{"TIME", `1700000000000`}, {"OPAQUE", `"dead"`},
		{"OBJLNK", `{"objectId":3,"objectInstanceId":0}`},
		{"INTEGER", `null`}, {"OPAQUE", `"zz"`}, {"UNKNOWN", `1`},
	} {
		f.Add(seed.typ, seed.raw)
	}
	f.Fuzz(func(t *testing.T, typ, raw string) {
		v, err := parseValue(typ, json.RawMessage(raw))
		if err != nil {
			return
		}
		types := map[string]lwm2m.Type{
			"STRING": lwm2m.TypeString, "CORELINK": lwm2m.TypeCorelnk,
			"BOOLEAN": lwm2m.TypeBoolean, "INTEGER": lwm2m.TypeInteger,
			"UNSIGNED_INTEGER": lwm2m.TypeUnsigned, "FLOAT": lwm2m.TypeFloat,
			"TIME": lwm2m.TypeTime, "OPAQUE": lwm2m.TypeOpaque, "OBJLNK": lwm2m.TypeObjlnk,
		}
		want, ok := types[strings.ToUpper(typ)]
		if !ok || v.Type != want {
			t.Fatalf("parseValue(%q, %q) returned type %v, want %v (known=%v)", typ, raw, v.Type, want, ok)
		}
	})
}

func FuzzParsePath(f *testing.F) {
	for _, path := range []string{"/", "/3/0/0", "/3/0/6/1", "/1/0", "", "/3//0", "/65535"} {
		f.Add(path)
	}
	f.Fuzz(func(t *testing.T, input string) {
		p, err := parsePath(strings.Split(input, "/"))
		if err != nil {
			return
		}
		again, err := parsePath(strings.Split(p.String(), "/"))
		if err != nil || again != p {
			t.Fatalf("path %q round trip via %q: %v, %v", input, p.String(), again, err)
		}
	})
}

func FuzzDecodeLeshanOSCORE(f *testing.F) {
	for _, raw := range []string{
		`{"rid":"01","sid":"02","msec":"000102030405060708090a0b0c0d0e0f","aead":10,"hkdf":-10}`,
		`{"rid":"01","sid":"02","msec":"000102030405060708090a0b0c0d0e0f"}`,
		`{"rid":"zz","sid":"02","msec":"000102030405060708090a0b0c0d0e0f"}`,
		`null`, `{}`, `{"rid":"01"}`, `[`,
	} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		p, err := decodeLeshanOSCORE(json.RawMessage(raw))
		if err != nil {
			return
		}
		again, err := decodeLeshanOSCORE(encodeOSCORE(p))
		if err != nil {
			t.Fatalf("accepted parameters do not decode after encoding: %v", err)
		}
		if string(encodeOSCORE(again)) != string(encodeOSCORE(p)) {
			t.Fatal("accepted parameters change after encode/decode")
		}
	})
}

func TestDecoderRejectsInvalidInputs(t *testing.T) {
	if _, err := parseValue("INTEGER", json.RawMessage(`null`)); err == nil {
		t.Error("INTEGER null accepted")
	}
	if _, err := parseValue("OPAQUE", json.RawMessage(`"zz"`)); err == nil {
		t.Error("invalid hex accepted")
	}
	if _, err := parsePath([]string{"3", "", "0"}); err == nil {
		t.Error("empty path segment accepted")
	}
	for _, raw := range []string{`null`, `{}`, `[`, `{"rid":"zz","sid":"02","msec":"000102030405060708090a0b0c0d0e0f"}`} {
		if _, err := decodeLeshanOSCORE(json.RawMessage(raw)); err == nil {
			t.Errorf("invalid OSCORE input %q accepted", raw)
		}
	}
}

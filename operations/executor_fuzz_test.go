package operations

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m"
)

func FuzzOperationValue(f *testing.F) {
	for _, seed := range [][2]string{
		{"integer", `42`}, {"integer", `"9007199254740992"`},
		{"unsigned", `"18446744073709551615"`}, {"float", `1.5`},
		{"float", `"NaN"`}, {"float", `"Infinity"`}, {"float", `"-Infinity"`},
		{"boolean", `false`}, {"string", `"U"`}, {"corelnk", `"</3/0>"`},
		{"opaque", `"AAEC"`}, {"time", `"2024-01-02T03:04:05Z"`},
		{"objlnk", `"3:0"`}, {"integer", `"bad"`},
	} {
		f.Add(seed[0], []byte(seed[1]))
	}
	f.Fuzz(func(t *testing.T, kind string, raw []byte) {
		v, err := decodeValue(kind, raw)
		if err != nil {
			return
		}
		encoded, err := json.Marshal(encodeValue(v))
		if err != nil {
			t.Fatalf("encode %q %q: %v", kind, raw, err)
		}
		got, err := decodeValue(kind, encoded)
		if err != nil || !v.Equal(got) {
			t.Fatalf("round trip %q %q -> %s: got %+v, want %+v, err %v", kind, raw, encoded, got, v, err)
		}
	})
}

func FuzzOperationDiscoverLinks(f *testing.F) {
	for _, seed := range []string{
		`</3>;ver="1.2",</3/0>;pmax=60;rt="sensor, room",</3/0/7>;dim=2`,
		`</3>;pmax=no`, `</3`, `</3>;dim`, `</>`, `</gateway/3/0>`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, payload []byte) {
		links, err := discoverLinks(payload)
		if err != nil {
			return
		}
		for _, link := range links {
			u, err := url.ParseRequestURI(link.Path)
			if err != nil || !strings.HasPrefix(u.Path, "/") || u.RawQuery != "" || u.Fragment != "" {
				t.Fatalf("invalid link path %q: %v", link.Path, err)
			}
		}
	})
}

func FuzzOperationAttributeQuery(f *testing.F) {
	for _, seed := range [][4]string{
		{"/3/0/0", "pmin", `10`, `{"pmin":10,"pmax":20}`},
		{"/3/0/0", "pmax", `20`, `{"pmin":null}`},
		{"/3/0/0", "pmin", `null`, `{}`}, {"/3/0/0", "gt", `1.5`, `null`},
		{"/3", "bad", `"bad"`, `{"bad":"bad"}`},
	} {
		f.Add(seed[0], seed[1], []byte(seed[2]), []byte(seed[3]))
	}
	f.Fuzz(func(t *testing.T, path, name string, raw, object []byte) {
		p, err := lwm2m.ParsePath(path)
		if err != nil {
			return
		}
		inputs := []map[string]json.RawMessage{{name: raw}}
		var values map[string]json.RawMessage
		if json.Unmarshal(object, &values) == nil {
			inputs = append(inputs, values)
		}
		for _, input := range inputs {
			query, err := attributeQuery(p, input)
			if err != nil {
				continue
			}
			for _, entry := range query {
				key, value, hasValue := strings.Cut(entry, "=")
				if key == "" || strings.ContainsAny(key, "&=") || (hasValue && (value == "" || strings.ContainsAny(value, "&="))) {
					t.Fatalf("malformed query entry %q", entry)
				}
			}
		}
	})
}

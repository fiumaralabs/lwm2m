package senml

import (
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/vectors"
)

func FuzzDecodePathsJSON(f *testing.F) {
	fuzzDecodePaths(f, JSON, ETCHJSON, "senml_json", "senml_etch_json")
}
func FuzzDecodePathsCBOR(f *testing.F) {
	fuzzDecodePaths(f, CBOR, ETCHCBOR, "senml_cbor", "senml_etch_cbor")
}

// Seed composite vectors directly; encode JSON vector paths as CBOR when needed.
func fuzzDecodePaths(f *testing.F, plain, etch Codec, names ...string) {
	count := 0
	for _, name := range append(names, "spec-examples") {
		vs, err := vectors.Load(name)
		if err != nil {
			f.Fatal(err)
		}
		for _, v := range vs {
			if v.ExpectedShape() != "paths" || !v.HasPayload() || v.ContentFormat == nil {
				continue
			}
			if plain.Format() == CBOR.Format() && *v.ContentFormat == int(JSON.Format()) {
				var names []string
				if err := v.ExpectedObject("paths", &names); err != nil {
					f.Fatal(err)
				}
				paths := make([]lwm2m.Path, len(names))
				for i, name := range names {
					paths[i], err = lwm2m.ParsePath(name)
					if err != nil {
						f.Fatal(err)
					}
				}
				b, err := plain.EncodePaths(paths)
				if err != nil {
					f.Fatal(err)
				}
				f.Add(b)
				count++
				continue
			}
			if *v.ContentFormat != int(plain.Format()) && *v.ContentFormat != int(etch.Format()) {
				continue
			}
			b, err := v.Payload()
			if err != nil {
				f.Fatal(err)
			}
			f.Add(b)
			count++
		}
	}
	if count == 0 {
		f.Fatal("no composite path vectors found")
	}
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, c := range []Codec{plain, etch} {
			paths, err := c.DecodePaths(b)
			if err != nil {
				if paths != nil {
					t.Fatalf("format %v: error %v returned non-nil paths %v", c.Format(), err, paths)
				}
				continue
			}
			for _, path := range paths {
				parsed, err := lwm2m.ParsePath(path.String())
				if err != nil || parsed != path {
					t.Fatalf("format %v: path %v did not round-trip: %v, %v", c.Format(), path, parsed, err)
				}
			}
		}
	})
}

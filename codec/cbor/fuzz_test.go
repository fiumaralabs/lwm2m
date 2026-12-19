package cbor

import (
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/vectors"
)

func FuzzDecode(f *testing.F) {
	vs, err := vectors.Load("cbor")
	if err != nil {
		f.Fatal(err)
	}
	for _, v := range vs {
		if !v.HasPayload() {
			continue
		}
		b, err := v.Payload()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		for typ := lwm2m.TypeNone; typ <= lwm2m.TypeCorelnk; typ++ {
			base, c := lwm2m.NewPath(3, 0, 13), (Codec{})
			s := lwm2m.SchemaFunc(func(lwm2m.Path) (lwm2m.ResourceDef, bool) {
				return lwm2m.ResourceDef{Type: typ}, true
			})
			nodes, err := c.Decode(base, b, s)
			if err != nil {
				continue
			}
			encoded, err := c.Encode(base, nodes)
			if err != nil {
				t.Fatalf("encode decoded %v: %v", typ, err)
			}
			again, err := c.Decode(base, encoded, s)
			if err != nil || !lwm2m.NodesEqual(nodes, again) {
				t.Fatalf("CBOR %v round trip: got %v, want %v, error %v", typ, again, nodes, err)
			}
		}
	})
}

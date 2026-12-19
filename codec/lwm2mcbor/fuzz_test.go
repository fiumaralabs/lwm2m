package lwm2mcbor

import (
	"bytes"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/vectors"
)

// FuzzDecode covers definite/indefinite maps, array keys and gateway prefixes
// from the golden vectors. Invalid payloads may fail, but must terminate safely.
func FuzzDecode(f *testing.F) {
	for _, name := range []string{"lwm2m_cbor", "spec-examples"} {
		vs, err := vectors.Load(name)
		if err != nil {
			f.Fatal(err)
		}
		for _, v := range vs {
			if v.ContentFormat == nil || *v.ContentFormat != int(lwm2m.FormatLwM2MCBOR) || !v.HasPayload() {
				continue
			}
			b, err := v.Payload()
			if err != nil {
				f.Fatal(err)
			}
			f.Add(b)
		}
	}
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = (Codec{}).Decode(lwm2m.Root, b, nil)
		base, c := lwm2m.NewPath(3, 0), (Codec{})
		for typ := lwm2m.TypeNone; typ <= lwm2m.TypeCorelnk; typ++ {
			for _, multiple := range []bool{false, true} {
				s := lwm2m.SchemaFunc(func(lwm2m.Path) (lwm2m.ResourceDef, bool) {
					return lwm2m.ResourceDef{Type: typ, Multiple: multiple}, true
				})
				nodes, err := c.Decode(base, b, s)
				// Empty maps are accepted for compatibility, but Encode requires nodes.
				if err != nil || len(nodes) == 0 {
					continue
				}
				encoded, err := c.Encode(base, nodes)
				if err != nil {
					t.Fatalf("encode decoded %v multiple=%v: %v", typ, multiple, err)
				}
				again, err := c.Decode(base, encoded, s)
				if err != nil {
					t.Fatalf("decode encoded %v multiple=%v: %v", typ, multiple, err)
				}
				reencoded, err := c.Encode(base, again)
				if err != nil || !bytes.Equal(encoded, reencoded) {
					t.Fatalf("CBOR %v multiple=%v round trip: %x != %x, error %v", typ, multiple, encoded, reencoded, err)
				}
			}
		}
	})
}

func TestEmptyTopMapCompatibility(t *testing.T) {
	for _, payload := range [][]byte{{0xa0}, {0xbf, 0xff}} {
		nodes, err := (Codec{}).Decode(lwm2m.Root, payload, nil)
		if err != nil || len(nodes) != 0 {
			t.Fatalf("Decode(%x) = %v, %v; want no nodes and no error", payload, nodes, err)
		}
		if _, err := (Codec{}).Encode(lwm2m.Root, nodes); err == nil {
			t.Fatalf("Encode decoded %x: want an error for no nodes", payload)
		}
	}
}

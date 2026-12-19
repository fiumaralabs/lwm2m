package tlv_test

import (
	"bytes"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/codec/tlv"
	"github.com/fiumaralabs/lwm2m/internal/vectors"
)

// FuzzDecode exercises raw records, typed values and the public decoder.
// Malformed input may return an error, but must not panic or hang.
func FuzzDecode(f *testing.F) {
	for _, name := range []string{"tlv", "spec-examples"} {
		vs, err := vectors.Load(name)
		if err != nil {
			f.Fatal(err)
		}
		for _, v := range vs {
			if name == "spec-examples" && (v.ContentFormat == nil || *v.ContentFormat != int(lwm2m.FormatTLV)) {
				continue
			}
			if !v.HasPayload() {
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
		_, _ = tlv.ParseRaw(b)
		for typ := lwm2m.TypeNone; typ <= lwm2m.TypeCorelnk; typ++ {
			_, _ = tlv.DecodeValue(typ, b)
			for _, multiple := range []bool{false, true} {
				s := lwm2m.SchemaFunc(func(lwm2m.Path) (lwm2m.ResourceDef, bool) {
					return lwm2m.ResourceDef{Type: typ, Multiple: multiple}, true
				})
				base := lwm2m.NewPath(3, 0)
				c := tlv.Codec{}
				nodes, err := c.Decode(base, b, s)
				if err != nil {
					continue
				}
				encoded, err := c.Encode(base, nodes)
				if err != nil {
					t.Fatalf("encode decoded %v: %v", typ, err)
				}
				again, err := c.Decode(base, encoded, s)
				if err != nil {
					t.Fatalf("decode encoded %v: %v", typ, err)
				}
				reencoded, err := c.Encode(base, again)
				if err != nil || !bytes.Equal(encoded, reencoded) {
					t.Fatalf("TLV %v round trip: %x != %x, error %v", typ, encoded, reencoded, err)
				}
			}
		}
		_, _ = (tlv.Codec{}).Decode(lwm2m.NewPath(3), b, nil)
		_, _ = (tlv.Codec{}).Decode(lwm2m.NewPath(3, 0, 6), b, nil)
	})
}

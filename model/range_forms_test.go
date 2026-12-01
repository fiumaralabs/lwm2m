package model_test

import (
	"errors"
	"math"
	"testing"

	lwm2m "github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/model"
)

func TestCheckValueRangeForms(t *testing.T) {
	registry := model.Default()
	obj4, ok := registry.Get(4, v(1, 0))
	if !ok {
		t.Fatal("object 4 missing")
	}
	obj13, ok := registry.Get(13, v(1, 0))
	if !ok {
		t.Fatal("object 13 missing")
	}
	hyphen := *obj4.Resources[9]
	bits := *obj13.Resources[0]
	if hyphen.Range != "0-999" || bits.Range != "8 bit" {
		t.Fatalf("registry ranges changed: %q, %q", hyphen.Range, bits.Range)
	}
	cases := []struct {
		name string
		r    model.Resource
		val  lwm2m.Value
		want error
	}{
		{"hyphen lower", hyphen, lwm2m.Integer(0), nil},
		{"hyphen upper", hyphen, lwm2m.Integer(999), nil},
		{"hyphen low", hyphen, lwm2m.Integer(-1), model.ErrRange},
		{"hyphen high", hyphen, lwm2m.Integer(1000), model.ErrRange},
		{"signed bits min", bits, lwm2m.Integer(-128), nil},
		{"signed bits max", bits, lwm2m.Integer(127), nil},
		{"signed bits low", bits, lwm2m.Integer(-129), model.ErrRange},
		{"signed bits high", bits, lwm2m.Integer(128), model.ErrRange},
		{"negative hyphen min", model.Resource{Type: lwm2m.TypeInteger, Range: "-128-127"}, lwm2m.Integer(-128), nil},
		{"negative hyphen low", model.Resource{Type: lwm2m.TypeInteger, Range: "-128-127"}, lwm2m.Integer(-129), model.ErrRange},
		{"negative hyphen high", model.Resource{Type: lwm2m.TypeInteger, Range: "-128-127"}, lwm2m.Integer(128), model.ErrRange},
		{"unsigned bits max", model.Resource{Type: lwm2m.TypeUnsigned, Range: "8 bit"}, lwm2m.Unsigned(255), nil},
		{"unsigned bits high", model.Resource{Type: lwm2m.TypeUnsigned, Range: "8 bit"}, lwm2m.Unsigned(256), model.ErrRange},
		{"unsigned 64", model.Resource{Type: lwm2m.TypeUnsigned, Range: "64 bit"}, lwm2m.Unsigned(math.MaxUint64), nil},
		{"signed 64", model.Resource{Type: lwm2m.TypeInteger, Range: "64 bit"}, lwm2m.Integer(math.MinInt64), nil},
		{"ambiguous prose", model.Resource{Type: lwm2m.TypeInteger, Range: "8 bits or more"}, lwm2m.Integer(1000), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.r.CheckValue(c.val)
			if !errors.Is(err, c.want) || (err == nil) != (c.want == nil) {
				t.Errorf("got %v, want %v", err, c.want)
			}
		})
	}
}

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
		{"alternative byte length valid", model.Resource{Type: lwm2m.TypeString, Range: "0 or 26 Bytes"}, lwm2m.String(""), nil},
		{"alternative byte length second", model.Resource{Type: lwm2m.TypeString, Range: "0 or 26 Bytes"}, lwm2m.String("abcdefghijklmnopqrstuvwxyz"), nil},
		{"alternative byte length invalid", model.Resource{Type: lwm2m.TypeString, Range: "0 or 26 Bytes"}, lwm2m.String("x"), model.ErrRange},
		{"comma opaque length invalid", model.Resource{Type: lwm2m.TypeOpaque, Range: "16,32,48"}, lwm2m.Opaque([]byte{1}), model.ErrRange},
		{"fixed byte length", model.Resource{Type: lwm2m.TypeString, Range: "12 bytes"}, lwm2m.String("abcdefghijkl"), nil},
		{"fixed byte length invalid", model.Resource{Type: lwm2m.TypeString, Range: "12 bytes"}, lwm2m.String("abc"), model.ErrRange},
		{"fixed opaque length invalid", model.Resource{Type: lwm2m.TypeOpaque, Range: "6 bytes"}, lwm2m.Opaque([]byte{1}), model.ErrRange},
		{"8-Bits in range", model.Resource{Type: lwm2m.TypeInteger, Range: "8-Bits"}, lwm2m.Integer(127), nil},
		{"8-Bits out of range", model.Resource{Type: lwm2m.TypeInteger, Range: "8-Bits"}, lwm2m.Integer(256), model.ErrRange},
		{"8 bits unsigned max", model.Resource{Type: lwm2m.TypeUnsigned, Range: "8 bits"}, lwm2m.Unsigned(255), nil},
		{"8 bits unsigned high", model.Resource{Type: lwm2m.TypeUnsigned, Range: "8 bits"}, lwm2m.Unsigned(256), model.ErrRange},
		{"signed bits min", bits, lwm2m.Integer(-128), nil},
		{"signed bits max", bits, lwm2m.Integer(127), nil},
		{"signed bits low", bits, lwm2m.Integer(-129), model.ErrRange},
		{"signed bits high", bits, lwm2m.Integer(256), model.ErrRange},
		{"negative hyphen min", model.Resource{Type: lwm2m.TypeInteger, Range: "-128-127"}, lwm2m.Integer(-128), nil},
		{"negative hyphen low", model.Resource{Type: lwm2m.TypeInteger, Range: "-128-127"}, lwm2m.Integer(-129), model.ErrRange},
		{"negative hyphen high", model.Resource{Type: lwm2m.TypeInteger, Range: "-128-127"}, lwm2m.Integer(128), model.ErrRange},
		{"unsigned bits max", model.Resource{Type: lwm2m.TypeUnsigned, Range: "8 bit"}, lwm2m.Unsigned(255), nil},
		{"unsigned bits high", model.Resource{Type: lwm2m.TypeUnsigned, Range: "8 bit"}, lwm2m.Unsigned(256), model.ErrRange},
		{"unsigned 64", model.Resource{Type: lwm2m.TypeUnsigned, Range: "64 bit"}, lwm2m.Unsigned(math.MaxUint64), nil},
		{"signed 64", model.Resource{Type: lwm2m.TypeInteger, Range: "64 bit"}, lwm2m.Integer(math.MinInt64), nil},
		{"unsigned large upper", model.Resource{Type: lwm2m.TypeUnsigned, Range: "0-9007199254740992"}, lwm2m.Unsigned(9007199254740992), nil},
		{"unsigned large above", model.Resource{Type: lwm2m.TypeUnsigned, Range: "0-9007199254740992"}, lwm2m.Unsigned(9007199254740993), model.ErrRange},
		{"signed large lower", model.Resource{Type: lwm2m.TypeInteger, Range: "-9007199254740992-9007199254740992"}, lwm2m.Integer(-9007199254740992), nil},
		{"signed large below", model.Resource{Type: lwm2m.TypeInteger, Range: "-9007199254740992-9007199254740992"}, lwm2m.Integer(-9007199254740993), model.ErrRange},
		{"signed large above", model.Resource{Type: lwm2m.TypeInteger, Range: "-9007199254740992-9007199254740992"}, lwm2m.Integer(9007199254740993), model.ErrRange},
		{"unsigned max above", model.Resource{Type: lwm2m.TypeUnsigned, Range: "0-18446744073709551614"}, lwm2m.Unsigned(math.MaxUint64), model.ErrRange},
		{"unsigned max inclusive", model.Resource{Type: lwm2m.TypeUnsigned, Range: "0-18446744073709551615"}, lwm2m.Unsigned(math.MaxUint64), nil},
		{"signed min inclusive", model.Resource{Type: lwm2m.TypeInteger, Range: "-9223372036854775808-9223372036854775807"}, lwm2m.Integer(math.MinInt64), nil},
		{"bounds beyond uint64", model.Resource{Type: lwm2m.TypeUnsigned, Range: "18446744073709551616-18446744073709551617"}, lwm2m.Unsigned(math.MaxUint64), model.ErrRange},
		{"negative unsigned bounds", model.Resource{Type: lwm2m.TypeUnsigned, Range: "-2--1"}, lwm2m.Unsigned(0), model.ErrRange},
		{"dot range exact", model.Resource{Type: lwm2m.TypeInteger, Range: "0..9007199254740992"}, lwm2m.Integer(9007199254740993), model.ErrRange},
		{"enum decimal leading zeros", model.Resource{Type: lwm2m.TypeInteger, Range: "08,09"}, lwm2m.Integer(8), nil},
		{"enum first", model.Resource{Type: lwm2m.TypeInteger, Range: "10,26"}, lwm2m.Integer(10), nil},
		{"enum second", model.Resource{Type: lwm2m.TypeInteger, Range: "10,26"}, lwm2m.Integer(26), nil},
		{"enum missing", model.Resource{Type: lwm2m.TypeInteger, Range: "10,26"}, lwm2m.Integer(11), model.ErrRange},
		{"multipart first", model.Resource{Type: lwm2m.TypeInteger, Range: "0..5, 10..20"}, lwm2m.Integer(3), nil},
		{"multipart second", model.Resource{Type: lwm2m.TypeInteger, Range: "0..5, 10..20"}, lwm2m.Integer(15), nil},
		{"multipart gap", model.Resource{Type: lwm2m.TypeInteger, Range: "0..5, 10..20"}, lwm2m.Integer(7), model.ErrRange},
		{"unsigned decimal precision", model.Resource{Type: lwm2m.TypeUnsigned, Range: "9007199254740992.0, 3"}, lwm2m.Unsigned(9007199254740993), model.ErrRange},
		{"unsigned exact", model.Resource{Type: lwm2m.TypeUnsigned, Range: "9007199254740992, 18446744073709551615"}, lwm2m.Unsigned(9007199254740993), model.ErrRange},
		{"float decimal", model.Resource{Type: lwm2m.TypeFloat, Range: "-1.5, 2.5..3.5, 7-9"}, lwm2m.Float(3), nil},
		{"float gap", model.Resource{Type: lwm2m.TypeFloat, Range: "-1.5, 2.5..3.5, 7-9"}, lwm2m.Float(4), model.ErrRange},
		{"malformed empty", model.Resource{Type: lwm2m.TypeInteger, Range: "1,,2"}, lwm2m.Integer(5), nil},
		{"malformed suffix after match", model.Resource{Type: lwm2m.TypeInteger, Range: "1,2,prose"}, lwm2m.Integer(5), nil},
		{"malformed text", model.Resource{Type: lwm2m.TypeInteger, Range: "a,b"}, lwm2m.Integer(5), nil},
		{"ambiguous prose", model.Resource{Type: lwm2m.TypeInteger, Range: "8 bits or more"}, lwm2m.Integer(1000), nil},
		{"string list invalid length", model.Resource{Type: lwm2m.TypeString, Range: "1,2"}, lwm2m.String("abc"), model.ErrRange},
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

func TestBundledBitmapAndLengthChoices(t *testing.T) {
	for _, version := range []model.Version{v(1, 0), v(2, 0), v(2, 1), v(3, 0), v(3, 1)} {
		obj, ok := model.Default().Get(20, version)
		if !ok {
			t.Fatalf("object 20 version %v missing", version)
		}
		r := obj.Resources[4013]
		for _, n := range []int64{128, 255} {
			if err := r.CheckValue(lwm2m.Integer(n)); err != nil {
				t.Errorf("version %v bitmap %d: %v", version, n, err)
			}
		}
		if err := r.CheckValue(lwm2m.Integer(256)); !errors.Is(err, model.ErrRange) {
			t.Errorf("version %v bitmap 256: %v", version, err)
		}
	}
	obj, ok := model.Default().Get(0, v(1, 0))
	if !ok {
		t.Fatal("object 0 missing")
	}
	r := obj.Resources[8]
	if r.Range != "16-32-48 bytes" {
		t.Fatalf("unexpected range %q", r.Range)
	}
	for _, n := range []int{16, 32, 48} {
		if err := r.CheckValue(lwm2m.Opaque(make([]byte, n))); err != nil {
			t.Errorf("length %d: %v", n, err)
		}
	}
	for _, n := range []int{0, 1, 17, 33, 49} {
		if err := r.CheckValue(lwm2m.Opaque(make([]byte, n))); !errors.Is(err, model.ErrRange) {
			t.Errorf("length %d: %v", n, err)
		}
	}
}

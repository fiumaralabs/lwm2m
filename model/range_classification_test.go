package model_test

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	lwm2m "github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/model"
)

// Keep this inventory explicit: a new registry spelling requires a decision,
// not just a match against the production parser's regular expressions.
func TestBundledRangeClassification(t *testing.T) {
	enforced := map[string]bool{}
	for _, text := range []string{
		"-110..-48", "-120..-25", "-140..-44", "-158..-44",
		"0-100", "0-255", "0-255 bytes", "0-4", "0-50", "0-6", "0-7", "0-8", "0-999",
		"0..1", "0..100", "0..11", "0..111", "0..15", "0..2", "0..200", "0..255", "0..255 bytes", "0..3", "0..31", "0..32", "0..4", "0..5", "0..50", "0..6", "0..65535", "0..7", "0..8", "0..9", "0..999",
		"1-65534", "1-65535", "1..15", "1..25", "1..256", "1..256 Bytes", "1..3", "1..32", "1..32 Bytes", "1..4", "1..63", "1..64", "1..64 Bytes", "1..65534", "1..9",
		"0 or 26 Bytes", "10 or 26 Bytes", "10,26", "16,32,48",
		"12", "12 Bytes", "12 bytes", "16-bit", "3", "3 Bytes", "32 bytes", "6", "6 bytes", "64", "64 Bytes", "8 bit", "8-Bits",
	} {
		enforced[text] = true
	}
	unenforced := map[string]string{
		"":               "No range specified.",
		"16-32-48 bytes": "Multiple opaque lengths are not parsed.",
		"1 bytes":        "Integer byte-width semantics are not explicit.",
		"2 bytes":        "Integer byte-width semantics are not explicit.",
		"255":            "A single integer could be a limit or an enumerated value.",
		"[1:4]":          "The notation does not specify inclusive bounds.",
		"The possible values are those listed in the LwM2M Core Specification": "Values are specified externally.",
		"The possible values of Resource are listed in 5.3.1.1":                "Values are specified externally.",
	}
	type typedRange struct {
		text string
		typ  lwm2m.Type
	}
	unenforcedTypes := map[typedRange]string{
		{"8 bit", lwm2m.TypeOpaque}: "Opaque bit widths do not specify byte padding.",
	}
	files, err := fs.Glob(model.CoreFS(), "registry/*.xml")
	if err != nil || len(files) == 0 {
		t.Fatalf("bundled registry: %v, %d files", err, len(files))
	}
	seen := map[string]bool{}
	for _, file := range files {
		data, err := fs.ReadFile(model.CoreFS(), file)
		if err != nil {
			t.Fatal(err)
		}
		objects, err := model.ParseXML(data)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, object := range objects {
			for _, resource := range object.Resources {
				text := resource.Range
				seen[text] = true
				if reason, ok := unenforced[text]; ok {
					if reason == "" {
						t.Errorf("%q: missing reason", text)
					}
					continue
				}
				if !enforced[text] {
					t.Errorf("%s /%d/%d: unclassified range %q", file, object.ID, resource.ID, text)
					continue
				}
				if reason, ok := unenforcedTypes[typedRange{text, resource.Type}]; ok {
					if reason == "" {
						t.Errorf("%q %s: missing reason", text, resource.Type)
					}
					continue
				}
				var invalid lwm2m.Value
				switch resource.Type {
				case lwm2m.TypeInteger:
					invalid = lwm2m.Integer(1000000000)
				case lwm2m.TypeUnsigned:
					invalid = lwm2m.Unsigned(1000000000)
				case lwm2m.TypeString:
					invalid = lwm2m.String(strings.Repeat("x", 1000))
				case lwm2m.TypeOpaque:
					invalid = lwm2m.Opaque(make([]byte, 1000))
				default:
					t.Errorf("%s /%d/%d: unclassified type %s for %q", file, object.ID, resource.ID, resource.Type, text)
					continue
				}
				if err := resource.CheckValue(invalid); !errors.Is(err, model.ErrRange) {
					t.Errorf("%s /%d/%d: %q classified enforced but invalid value got %v", file, object.ID, resource.ID, text, err)
				}
			}
		}
	}
	for text := range enforced {
		if !seen[text] {
			t.Errorf("stale enforced classification %q", text)
		}
	}
	for text := range unenforced {
		if !seen[text] {
			t.Errorf("stale unenforced classification %q", text)
		}
	}
}

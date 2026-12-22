package model

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	lwm2m "github.com/fiumaralabs/lwm2m"
)

// Schema is one client's object model: the definitions of the objects it
// registered, at the versions it registered. It implements lwm2m.Schema.
type Schema struct {
	objs map[uint16]*Object
}

var _ lwm2m.Schema = (*Schema)(nil)

// Schema builds a client schema from its object list (object ID -> version,
// as resolved with ResolveVersion). Objects with no known definition are
// left out, so their resources are unknown to codecs.
func (r *Registry) Schema(objects map[uint16]Version) *Schema {
	s := &Schema{objs: map[uint16]*Object{}}
	for id, v := range objects {
		if o, ok := r.Get(id, v); ok {
			s.objs[id] = o
		}
	}
	return s
}

// Object returns the client's definition of object id.
func (s *Schema) Object(id uint16) (*Object, bool) {
	o, ok := s.objs[id]
	return o, ok
}

// ResourceModel returns the full definition of the resource p points into
// (p is /o/i/r or /o/i/r/ri).
func (s *Schema) ResourceModel(p lwm2m.Path) (*Resource, bool) {
	if p.Len() < 3 {
		return nil, false
	}
	o, ok := s.objs[p.Object()]
	if !ok {
		return nil, false
	}
	return o.Resource(p.Resource())
}

// Resource implements lwm2m.Schema.
func (s *Schema) Resource(p lwm2m.Path) (lwm2m.ResourceDef, bool) {
	r, ok := s.ResourceModel(p)
	if !ok {
		return lwm2m.ResourceDef{}, false
	}
	return r.Def(), true
}

var (
	ErrUnknownObject   = errors.New("model: unknown object")
	ErrUnknownResource = errors.New("model: unknown resource")
	ErrNotWritable     = errors.New("model: resource not writable")
	ErrNotExecutable   = errors.New("model: resource not executable")
	ErrType            = errors.New("model: wrong value type")
	ErrRange           = errors.New("model: value out of range")
	ErrNotMultiple     = errors.New("model: resource is single-instance")
	ErrMissing         = errors.New("model: mandatory resource missing")
)

var rangeRE = regexp.MustCompile(`^(-?\d+(?:\.\d+)?)\.\.(-?\d+(?:\.\d+)?)(?i:\s*bytes?)?$`)
var hyphenRangeRE = regexp.MustCompile(`^(-?\d+)-(-?\d+)(?i:\s*bytes?)?$`)
var fixedLengthRE = regexp.MustCompile(`^(\d+)(?i:\s*bytes?)?$`)
var lengthChoicesRE = regexp.MustCompile(`^(\d+(?:(?:,\s*| or )\d+)+)(?i:\s*bytes?)?$`)
var hyphenLengthChoicesRE = regexp.MustCompile(`^(\d+(?:-\d+){2,})(?i:\s*bytes?)$`)
var bitRangeRE = regexp.MustCompile(`^(\d+)(?:-|\s+)(?i:bits?)$`)
var numericPartRE = regexp.MustCompile(`^(?:-?\d+(?:\.\d+)?\.\.-?\d+(?:\.\d+)?|-?\d+--?\d+|-?\d+(?:\.\d+)?)$`)
var numericValueRE = regexp.MustCompile(`^-?\d+(?:\.\d+)?$`)

// CheckValue type-checks v against the resource (Core App. C, DT-02) and
// enforces inclusive numeric ranges and integer bit widths (including N-Bits).
// Integer bit widths accept signed negatives and nonnegative bitmap values;
// for String and Opaque it enforces recognized octet lengths and alternatives
// (Core App. D.1). Unrecognized range text is not enforced.
func (r *Resource) CheckValue(v lwm2m.Value) error {
	if r.Type == lwm2m.TypeNone || v.Type != r.Type {
		return fmt.Errorf("%w: resource %d is %s, value is %s", ErrType, r.ID, r.Type, v.Type)
	}
	if v.Type == lwm2m.TypeString && !utf8.ValidString(v.Str) {
		return fmt.Errorf("%w: resource %d: string is not UTF-8", ErrType, r.ID)
	}
	if enum, ok := stringEnum(r.Range); ok && v.Type == lwm2m.TypeString {
		if !slices.Contains(enum, v.Str) { // a quoted list is a string enumeration (OBJ-02)
			return fmt.Errorf("%w: resource %d: %q not in %s", ErrRange, r.ID, v.Str, r.Range)
		}
		return nil
	}
	if v.Type == lwm2m.TypeString || v.Type == lwm2m.TypeOpaque {
		m := lengthChoicesRE.FindStringSubmatch(r.Range)
		if m == nil {
			m = hyphenLengthChoicesRE.FindStringSubmatch(r.Range)
		}
		if m != nil {
			length := len(v.Str)
			if v.Type == lwm2m.TypeOpaque {
				length = len(v.Bytes)
			}
			choices := strings.ReplaceAll(m[1], " or ", ",")
			choices = strings.ReplaceAll(choices, "-", ",")
			for _, choice := range strings.Split(choices, ",") {
				n, err := strconv.ParseUint(strings.TrimSpace(choice), 10, 64)
				if err == nil && n == uint64(length) {
					return nil
				}
			}
			return fmt.Errorf("%w: resource %d: length %d not in %s", ErrRange, r.ID, length, r.Range)
		}
		if m := fixedLengthRE.FindStringSubmatch(r.Range); m != nil {
			resource := *r
			resource.Range = m[1] + ".." + m[1]
			return resource.CheckValue(v)
		}
	}
	if strings.Contains(r.Range, ",") && (v.Type == lwm2m.TypeInteger || v.Type == lwm2m.TypeUnsigned || v.Type == lwm2m.TypeFloat) {
		parts := strings.Split(r.Range, ",")
		for i, part := range parts {
			part = strings.TrimSpace(part)
			if !numericPartRE.MatchString(part) {
				return nil
			}
			if numericValueRE.MatchString(part) {
				part += ".." + part
			}
			parts[i] = part
		}
		for _, part := range parts {
			if v.Type == lwm2m.TypeInteger || v.Type == lwm2m.TypeUnsigned {
				m := rangeRE.FindStringSubmatch(part)
				if m == nil {
					m = hyphenRangeRE.FindStringSubmatch(part)
				}
				lo, _ := new(big.Rat).SetString(m[1])
				hi, _ := new(big.Rat).SetString(m[2])
				value := new(big.Int)
				if v.Type == lwm2m.TypeInteger {
					value.SetInt64(v.Int)
				} else {
					value.SetUint64(v.Uint)
				}
				x := new(big.Rat).SetInt(value)
				if x.Cmp(lo) >= 0 && x.Cmp(hi) <= 0 {
					return nil
				}
				continue
			}
			resource := *r
			resource.Range = part
			if resource.CheckValue(v) == nil {
				return nil
			}
		}
		return fmt.Errorf("%w: resource %d: %s not in %s", ErrRange, r.ID, v, r.Range)
	}
	if m := bitRangeRE.FindStringSubmatch(r.Range); m != nil {
		bits, err := strconv.Atoi(m[1])
		if err != nil || bits < 1 || bits > 64 {
			return nil
		}
		out := false
		switch v.Type {
		case lwm2m.TypeInteger:
			if bits < 64 {
				limit := int64(1) << (bits - 1)
				out = v.Int < -limit || (v.Int >= 0 && uint64(v.Int) >= uint64(1)<<bits)
			}
		case lwm2m.TypeUnsigned:
			if bits < 64 {
				out = v.Uint >= uint64(1)<<bits
			}
		}
		if out {
			return fmt.Errorf("%w: resource %d: %s not in %s", ErrRange, r.ID, v, r.Range)
		}
		return nil
	}
	m := rangeRE.FindStringSubmatch(r.Range)
	if m == nil {
		m = hyphenRangeRE.FindStringSubmatch(r.Range)
	}
	if m == nil {
		return nil
	}
	// Keep integer bounds exact, including bounds outside the value's type.
	loInt, loOK := new(big.Int).SetString(m[1], 10)
	hiInt, hiOK := new(big.Int).SetString(m[2], 10)
	if loOK && hiOK {
		var value *big.Int
		switch v.Type {
		case lwm2m.TypeInteger, lwm2m.TypeTime:
			value = big.NewInt(v.Int)
		case lwm2m.TypeUnsigned:
			value = new(big.Int).SetUint64(v.Uint)
		}
		if value != nil {
			if value.Cmp(loInt) < 0 || value.Cmp(hiInt) > 0 {
				return fmt.Errorf("%w: resource %d: %s not in %s", ErrRange, r.ID, v, r.Range)
			}
			return nil
		}
	}
	lo, _ := strconv.ParseFloat(m[1], 64)
	hi, _ := strconv.ParseFloat(m[2], 64)
	var x float64
	switch v.Type {
	case lwm2m.TypeInteger, lwm2m.TypeTime:
		x = float64(v.Int)
	case lwm2m.TypeUnsigned:
		x = float64(v.Uint)
	case lwm2m.TypeFloat:
		x = v.Float
	case lwm2m.TypeString:
		x = float64(len(v.Str))
	case lwm2m.TypeOpaque:
		x = float64(len(v.Bytes))
	default:
		return nil
	}
	if !(x >= lo && x <= hi) {
		return fmt.Errorf("%w: resource %d: %s not in %s", ErrRange, r.ID, v, r.Range)
	}
	return nil
}

// checkNode validates one node's shape and value against the schema.
func (s *Schema) checkNode(n lwm2m.Node) (*Resource, error) {
	if n.Path.Len() < 2 {
		return nil, fmt.Errorf("model: %s: not an instance or resource path", n.Path)
	}
	if _, ok := s.objs[n.Path.Object()]; !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownObject, n.Path)
	}
	if n.Kind == lwm2m.KindEmptyInstance {
		return nil, nil
	}
	r, ok := s.ResourceModel(n.Path)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownResource, n.Path)
	}
	if (n.Path.IsResourceInstance() || n.Kind == lwm2m.KindEmptyMultiple) && !r.Multiple {
		return nil, fmt.Errorf("%w: %s", ErrNotMultiple, n.Path)
	}
	if n.Kind == lwm2m.KindValue {
		if r.Multiple && !n.Path.IsResourceInstance() {
			return nil, fmt.Errorf("model: %s: multi-instance resource needs a resource-instance path", n.Path)
		}
		if err := r.CheckValue(n.Value); err != nil {
			return nil, fmt.Errorf("%s: %w", n.Path, err)
		}
	}
	return r, nil
}

// CheckWrite validates a Write or Write-Composite payload before it is sent
// (DM-06): every resource is known, writable, of the right type and range,
// and resource-instance paths only target multi-instance resources.
func (s *Schema) CheckWrite(nodes []lwm2m.Node) error {
	for _, n := range nodes {
		r, err := s.checkNode(n)
		if err != nil {
			return err
		}
		if r != nil && !r.Writable() {
			return fmt.Errorf("%w: %s", ErrNotWritable, n.Path)
		}
	}
	return nil
}

// CheckCreate validates a Create payload for object obj (DM-09): all nodes
// belong to obj and type-check, and every mandatory writable resource is
// present. Read-only values are allowed (the client ignores them, DM-09);
// mandatory read-only and executable resources are the client's to create.
func (s *Schema) CheckCreate(obj uint16, nodes []lwm2m.Node) error {
	o, ok := s.objs[obj]
	if !ok {
		return fmt.Errorf("%w: /%d", ErrUnknownObject, obj)
	}
	seen := map[uint16]bool{}
	for _, n := range nodes {
		if n.Path.Object() != obj {
			return fmt.Errorf("model: %s: not in object /%d", n.Path, obj)
		}
		r, err := s.checkNode(n)
		if err != nil {
			return err
		}
		if r != nil {
			seen[r.ID] = true
		}
	}
	for _, r := range o.Resources {
		if r.Mandatory && r.Writable() && !seen[r.ID] {
			return fmt.Errorf("%w: /%d/%d %s", ErrMissing, obj, r.ID, r.Name)
		}
	}
	return nil
}

// CheckExecute validates an Execute target: a known executable resource
// (Core §6.3.5; an executable resource is Single, so p is /o/i/r).
func (s *Schema) CheckExecute(p lwm2m.Path) error {
	if !p.IsResource() {
		return fmt.Errorf("model: execute %s: not a resource path", p)
	}
	r, ok := s.ResourceModel(p)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownResource, p)
	}
	if !r.Executable() {
		return fmt.Errorf("%w: %s", ErrNotExecutable, p)
	}
	return nil
}

var enumRE = regexp.MustCompile(`^\s*"[^"]*"(\s*,\s*"[^"]*")*\s*$`)

// stringEnum parses a RangeEnumeration of quoted strings ("a","b").
func stringEnum(r string) ([]string, bool) {
	if !enumRE.MatchString(r) {
		return nil, false
	}
	var out []string
	for _, part := range strings.Split(r, ",") {
		part = strings.TrimSpace(part)
		out = append(out, part[1:len(part)-1])
	}
	return out, true
}

// CheckInstances checks a client's instance count of an object against
// its template (C App. D.1, OBJ-02): a Single object has at most one
// instance, a Mandatory Single object exactly one.
func (o *Object) CheckInstances(n int) error {
	switch {
	case !o.Multiple && n > 1:
		return fmt.Errorf("%w: object %d is single-instance, client has %d", ErrNotMultiple, o.ID, n)
	case !o.Multiple && o.Mandatory && n != 1:
		return fmt.Errorf("%w: mandatory single-instance object %d has %d instances", ErrMissing, o.ID, n)
	}
	return nil
}

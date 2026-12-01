package bootstrap

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/fiumaralabs/lwm2m"
)

func TestSecurityAdditionalResources(t *testing.T) {
	cases := []struct {
		name, input, path string
		value             lwm2m.Value
	}{
		{"sms mode zero", `{"smsSecurityMode":"RESERVED"}`, "/0/0/6", lwm2m.Integer(0)},
		{"sms parameters", `{"smsBindingKeyParam":[0,255]}`, "/0/0/7", lwm2m.Opaque([]byte{0, 255})},
		{"sms secret", `{"smsBindingKeySecret":[1,254]}`, "/0/0/8", lwm2m.Opaque([]byte{1, 254})},
		{"sms number", `{"serverSmsNumber":"+123"}`, "/0/0/9", lwm2m.String("+123")},
		{"matching type", `{"matchingType":0}`, "/0/0/13", lwm2m.Integer(0)},
		{"certificate usage", `{"certificateUsage":0}`, "/0/0/15", lwm2m.Integer(0)},
		{"cipher suite", `{"cipherSuite":[49195]}`, "/0/0/16/0", lwm2m.Integer(49195)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cfg SecurityConfig
			if err := json.Unmarshal([]byte(tc.input), &cfg); err != nil {
				t.Fatal(err)
			}
			ns := cfg.nodes(lwm2m.NewPath(0, 0))
			want := lwm2m.ValueNode(lwm2m.MustParsePath(tc.path), tc.value)
			found := false
			for _, n := range ns {
				if n.Path == want.Path && n.Value.Equal(want.Value) {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing node %v in %v", want, ns)
			}
			encoded, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			var expected map[string]any
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.input), &expected); err != nil {
				t.Fatal(err)
			}
			for k, v := range expected {
				if !reflect.DeepEqual(got[k], v) {
					t.Errorf("round trip %s = %v, want %v", k, got[k], v)
				}
			}
		})
	}
	var empty SecurityConfig
	for _, n := range empty.nodes(lwm2m.NewPath(0, 0)) {
		switch n.Path.Resource() {
		case 6, 7, 8, 9, 13, 15, 16:
			t.Errorf("unexpected optional node %v", n)
		}
	}
}

func TestSMSSecurityModeJSON(t *testing.T) {
	for _, input := range []string{`"RESERVED"`, `"SPS_DEVICE"`, `"SPS_SMARTCARD"`, `"NO_SEC"`, `"PROPRIETARY"`, `204`} {
		var mode SMSSecurityMode
		if err := json.Unmarshal([]byte(input), &mode); err != nil {
			t.Fatal(input, err)
		}
		b, err := json.Marshal(mode)
		if err != nil {
			t.Fatal(err)
		}
		var round SMSSecurityMode
		if err := json.Unmarshal(b, &round); err != nil || mode != round {
			t.Fatalf("%s -> %s: %v", input, b, err)
		}
	}
	var mode SMSSecurityMode
	if json.Unmarshal([]byte(`"INVALID"`), &mode) == nil {
		t.Fatal("accepted unknown SMS mode")
	}
}

func TestSecurityCipherSuiteInstances(t *testing.T) {
	s := SecurityConfig{SecurityMode: ModeNoSec, DTLSTLSCiphersuite: []uint32{0, 0x12345678}}
	nodes := s.nodes(lwm2m.NewPath(0, 1))
	for i, value := range s.DTLSTLSCiphersuite {
		want := lwm2m.ValueNode(lwm2m.NewPath(0, 1, 16, uint16(i)), lwm2m.Integer(int64(value)))
		found := false
		for _, n := range nodes {
			if n.Path == want.Path && n.Value.Equal(want.Value) {
				found = true
			}
		}
		if !found {
			t.Errorf("missing %v", want)
		}
	}
}

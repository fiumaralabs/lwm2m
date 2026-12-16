package main

import (
	"reflect"
	"testing"
)

func TestFirmwareOrigins(t *testing.T) {
	for _, tc := range []struct {
		name                                           string
		udp, dtls                                      bool
		bind, secureBind, advertised, secureAdvertised string
		want                                           map[string]string
		bad                                            bool
	}{
		{name: "explicit bind", udp: true, bind: "127.0.0.1:5693", want: map[string]string{"coap": "coap://127.0.0.1:5693"}},
		{name: "wildcard not advertised", udp: true, bind: ":5693", want: map[string]string{}},
		{name: "advertised wildcard", udp: true, dtls: true, bind: ":5693", secureBind: ":5694", advertised: "coap://fw.example:5693", secureAdvertised: "coaps://fw.example:5694", want: map[string]string{"coap": "coap://fw.example:5693", "coaps": "coaps://fw.example:5694"}},
		{name: "disabled", bind: ":5693", advertised: "coap://fw.example:5693", want: map[string]string{}},
		{name: "bad URI", udp: true, bind: ":5693", advertised: "https://fw.example", bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := firmwareOrigins(tc.udp, tc.dtls, tc.bind, tc.secureBind, tc.advertised, tc.secureAdvertised)
			if (err != nil) != tc.bad || !tc.bad && !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, %v; want %v bad=%v", got, err, tc.want, tc.bad)
			}
		})
	}
}

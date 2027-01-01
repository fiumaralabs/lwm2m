// Package admission contains proposed contract fixtures, not hook implementation tests.
package admission

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
)

type pathFixture struct {
	Name          string `json:"name"`
	Operation     string `json:"operation"`
	Authenticated bool   `json:"authenticated"`
	Admitted      bool   `json:"admitted"`
	AutoProvision bool   `json:"auto_provision"`
	Consult       bool   `json:"consult"`
}

func TestQualifyingPaths(t *testing.T) {
	data, err := os.ReadFile("testdata/paths.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []pathFixture
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	want := map[string]pathFixture{
		"first register":          {"first register", "Register", true, false, false, true},
		"first update":            {"first update", "Update", true, false, false, true},
		"first send":              {"first send", "Send", true, false, false, true},
		"first notify":            {"first notify", "Notify", true, false, false, true},
		"auto-provision register": {"auto-provision register", "Register", true, false, true, true},
		"auto-provision update":   {"auto-provision update", "Update", true, false, true, true},
		"auto-provision send":     {"auto-provision send", "Send", true, false, true, true},
		"auto-provision notify":   {"auto-provision notify", "Notify", true, false, true, true},
		"already admitted":        {"already admitted", "Register", true, true, false, false},
		"admitted update":         {"admitted update", "Update", true, true, false, false},
		"admitted send":           {"admitted send", "Send", true, true, false, false},
		"admitted notify":         {"admitted notify", "Notify", true, true, false, false},
		"bootstrap":               {"bootstrap", "Bootstrap", true, false, false, false},
		"security":                {"security", "Security", true, false, false, false},
		"unauthenticated":         {"unauthenticated", "Register", false, false, false, false},
	}
	seen := map[string]bool{}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			expected, ok := want[c.Name]
			if !ok || seen[c.Name] || c != expected {
				t.Errorf("unexpected or duplicate fixture: %+v", c)
			}
			seen[c.Name] = true
		})
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("missing fixture %q", name)
		}
	}
}

// The server core has no admission hook; the one of lwm2md is a Store. Replace
// this guard with a real default-off and no-outbound-call test when admission
// configuration is introduced. MaxConcurrentAdmissions only limits how many
// Registers are in Authorize and the Store, and by default there is no Authorize
// and the Store is in memory.
func TestDefaultConfigHasNoAdmissionHook(t *testing.T) {
	typ := reflect.TypeOf(server.Config{})
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		if name != "MaxConcurrentAdmissions" && strings.Contains(strings.ToLower(name), "admission") {
			t.Errorf("admission configuration %s added: test actual defaults and outbound calls", name)
		}
	}
	s := server.New(server.Config{})
	defer s.Close()
	cfg := s.Config()
	if _, memory := cfg.Store.(*server.MemoryStore); !memory || cfg.Authorize != nil || cfg.MaxConcurrentAdmissions != 64 {
		t.Errorf("defaults: store %T, Authorize set %v, limit %d; want in memory, not set, 64", cfg.Store, cfg.Authorize != nil, cfg.MaxConcurrentAdmissions)
	}
}

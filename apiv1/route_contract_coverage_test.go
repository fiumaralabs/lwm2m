package apiv1

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

// uncoveredContractRoutes compares the router's method/path inventory with
// separately established contract coverage. It does not itself establish coverage.
func uncoveredContractRoutes(routes []openAPIRoute, covered, allow map[string]bool) []string {
	var missing []string
	for _, route := range routes {
		path := strings.Join(route.segments, "/")
		for method, registered := range route.methods {
			key := method + " " + path
			if registered && !covered[key] && !allow[key] {
				missing = append(missing, key)
			}
		}
	}
	sort.Strings(missing)
	return missing
}

// TestRouteContractCoverage compares and exercises the route probes against
// the router's OpenAPI-backed gate.
func TestRouteContractCoverage(t *testing.T) {
	covered := make(map[string]bool, len(openAPIRoutes))
	for _, route := range openAPIRoutes {
		covered[route.Method+" "+route.Path] = true
	}
	// OSCORE credential semantics are in flight in #415; generic route probes
	// do not establish that contract, even though the paths are shared.
	allow := map[string]bool{
		"GET /v1/devices/{ep}/credentials":    true,
		"PUT /v1/devices/{ep}/credentials":    true,
		"DELETE /v1/devices/{ep}/credentials": true,
	}
	for key := range allow {
		delete(covered, key)
	}
	if missing := uncoveredContractRoutes(openAPIGateRoutes, covered, allow); len(missing) > 0 {
		t.Errorf("routes missing contract probes:\n%s", strings.Join(missing, "\n"))
	}
	testOpenAPIInventoryRoutes(t)
}

func TestUncoveredContractRoutes(t *testing.T) {
	routes := []openAPIRoute{
		{segments: []string{"", "v1", "devices", "{ep}"}, methods: map[string]bool{"GET": true, "DELETE": true}},
		{segments: []string{"", "v1", "info"}, methods: map[string]bool{"GET": true}},
	}
	covered := map[string]bool{"GET /v1/info": true}
	allow := map[string]bool{"DELETE /v1/devices/{ep}": true}
	want := []string{"GET /v1/devices/{ep}"}
	if got := uncoveredContractRoutes(routes, covered, allow); !reflect.DeepEqual(got, want) {
		t.Fatalf("uncovered routes = %v, want %v", got, want)
	}
	covered[want[0]] = true
	if got := uncoveredContractRoutes(routes, covered, allow); len(got) != 0 {
		t.Fatalf("uncovered routes after adding coverage: %v", got)
	}
}

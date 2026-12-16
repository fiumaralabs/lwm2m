// Package firmwareowner resolves reserved firmware paths to tenants.
package firmwareowner

import "strings"

type ownerLookup interface {
	FirmwareOwner(id string) (string, bool)
}

// Lookup resolves only the reserved /fw/<id> namespace. Operator files must
// never be passed as reserved paths, even if their names match a record ID.
func Lookup(store any, path string) (string, bool) {
	id, ok := strings.CutPrefix(path, "/fw/")
	if !ok || id == "" || id == "." || id == ".." || strings.Contains(id, "/") {
		return "", false
	}
	owners, ok := store.(ownerLookup)
	if !ok {
		return "", false
	}
	tenant, ok := owners.FirmwareOwner(id)
	if !ok || tenant == "" {
		return "", false
	}
	return tenant, true
}

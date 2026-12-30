// Package firmwareowner resolves reserved firmware paths to tenants.
package firmwareowner

import "strings"

type ownerLookup interface {
	FirmwareOwner(id string) (string, bool)
}

type checkedOwnerLookup interface {
	FirmwareOwnerChecked(id string) (tenant string, ok bool, err error)
}

// Lookup resolves only the reserved /fw/<id> namespace. Operator files must
// never be passed as reserved paths, even if their names match a record ID.
func Lookup(store any, path string) (string, bool) {
	tenant, ok, err := LookupChecked(store, path)
	return tenant, ok && err == nil
}

// LookupChecked is Lookup, but reports a failed read when the store has a
// FirmwareOwnerChecked method.
func LookupChecked(store any, path string) (string, bool, error) {
	id, ok := strings.CutPrefix(path, "/fw/")
	if !ok || id == "" || id == "." || id == ".." || strings.Contains(id, "/") {
		return "", false, nil
	}
	var tenant string
	var err error
	switch owners := store.(type) {
	case checkedOwnerLookup:
		tenant, ok, err = owners.FirmwareOwnerChecked(id)
	case ownerLookup:
		tenant, ok = owners.FirmwareOwner(id)
	default:
		return "", false, nil
	}
	if err != nil || !ok || tenant == "" {
		return "", false, err
	}
	return tenant, true, nil
}

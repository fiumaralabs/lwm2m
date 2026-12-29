package postgres

import (
	"database/sql"
	"encoding/json"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

// SetProfile atomically updates a device's profile.
func (s *Devices) SetProfile(tenant, endpoint, profile string) (store.Device, error) {
	return s.PatchDevice(tenant, endpoint, store.DevicePatch{Profile: &profile})
}

// PatchDevice atomically replaces the provided metadata fields.
func (s *Devices) PatchDevice(tenant, endpoint string, patch store.DevicePatch) (store.Device, error) {
	var d store.Device
	tx, err := s.db.Begin()
	if err != nil {
		return d, err
	}
	defer tx.Rollback()
	var payload []byte
	err = tx.QueryRow("SELECT payload FROM devices WHERE tenant=$1 AND endpoint=$2 FOR UPDATE", tenant, endpoint).Scan(&payload)
	if err == sql.ErrNoRows {
		return d, store.ErrDeviceNotFound
	}
	if err != nil {
		return d, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(payload, &fields); err != nil {
		return d, err
	}
	values := map[string]any{"updatedAt": time.Now().UTC()}
	if patch.Name != nil {
		values["name"] = *patch.Name
	}
	if patch.Profile != nil {
		values["profile"] = *patch.Profile
	}
	if patch.Labels != nil {
		values["labels"] = *patch.Labels
	}
	for key, value := range values {
		fields[key], err = json.Marshal(value)
		if err != nil {
			return d, err
		}
	}
	payload, err = json.Marshal(fields)
	if err != nil {
		return d, err
	}
	if _, err = tx.Exec("UPDATE devices SET payload=$1 WHERE tenant=$2 AND endpoint=$3", string(payload), tenant, endpoint); err != nil {
		return d, err
	}
	if err = json.Unmarshal(payload, &d); err != nil {
		return store.Device{}, err
	}
	if err = tx.Commit(); err != nil {
		return store.Device{}, err
	}
	return d, nil
}

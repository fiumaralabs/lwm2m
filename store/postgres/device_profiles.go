package postgres

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

// DeviceProfiles shares the connection pool and lifetime of its owning DB.
// Methods without an error return panic on database failures.
type DeviceProfiles struct{ db *sql.DB }

var _ apiv1.DeviceProfileStore = (*DeviceProfiles)(nil)

// DeviceProfiles returns a profile store using the shared pool.
func (d *DB) DeviceProfiles() apiv1.DeviceProfileStore { return &DeviceProfiles{db: d.db} }

const profileColumns = `id,name,observations,attributes,on_register,timeseries,bootstrap_template`
const profileInsert = `INSERT INTO device_profiles(tenant,id,name,observations,attributes,on_register,timeseries,bootstrap_template) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`

func profileArgs(tenant string, p apiv1.DeviceProfile) []any {
	return []any{tenant, p.ID, p.Name, []byte(p.Observations), []byte(p.Attributes), []byte(p.OnRegister), []byte(p.Timeseries), []byte(p.BootstrapTemplate)}
}
func (s *DeviceProfiles) Create(tenant string, p apiv1.DeviceProfile) error {
	_, err := s.db.Exec(profileInsert, profileArgs(tenant, p)...)
	return err
}
func (s *DeviceProfiles) ReplayResult(tenant, key string) (apiv1.ProfileCreateResult, bool) {
	if key == "" {
		return apiv1.ProfileCreateResult{}, false
	}
	var b []byte
	err := s.db.QueryRow(`SELECT body FROM device_profile_replays WHERE tenant=$1 AND key=$2 AND expires>$3`, tenant, key, time.Now().UnixNano()).Scan(&b)
	if err == sql.ErrNoRows {
		return apiv1.ProfileCreateResult{}, false
	}
	if err != nil {
		panic(fmt.Errorf("device profile replay: %w", err))
	}
	var result apiv1.ProfileCreateResult
	if err = json.Unmarshal(b, &result); err != nil {
		panic(fmt.Errorf("device profile replay: %w", err))
	}
	return result, true
}
func (s *DeviceProfiles) CreateResult(tenant, key string, result apiv1.ProfileCreateResult) (apiv1.ProfileCreateResult, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return apiv1.ProfileCreateResult{}, err
	}
	defer tx.Rollback()
	now := time.Now()
	if key != "" {
		// Serialize retries for the same tenant and key, including absent rows.
		if _, err = tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, fmt.Sprintf("%d:%s%s", len(tenant), tenant, key)); err != nil {
			return apiv1.ProfileCreateResult{}, err
		}
		now = time.Now()
		var b []byte
		err = tx.QueryRow(`SELECT body FROM device_profile_replays WHERE tenant=$1 AND key=$2 AND expires>$3`, tenant, key, now.UnixNano()).Scan(&b)
		if err == nil {
			var r apiv1.ProfileCreateResult
			err = json.Unmarshal(b, &r)
			return r, err
		}
		if err != sql.ErrNoRows {
			return apiv1.ProfileCreateResult{}, err
		}
	}
	if result.Profile != nil {
		if _, err = tx.Exec(profileInsert, profileArgs(tenant, *result.Profile)...); err != nil {
			return apiv1.ProfileCreateResult{}, err
		}
	}
	if key != "" {
		if _, err = tx.Exec(`DELETE FROM device_profile_replays WHERE tenant=$1 AND key=$2 AND expires<=$3`, tenant, key, now.UnixNano()); err != nil {
			return apiv1.ProfileCreateResult{}, err
		}
		if _, err = tx.Exec(`DELETE FROM device_profile_replays WHERE ctid IN (SELECT ctid FROM device_profile_replays WHERE expires<=$1 ORDER BY expires LIMIT 100 FOR UPDATE SKIP LOCKED)`, now.UnixNano()); err != nil {
			return apiv1.ProfileCreateResult{}, err
		}
		b, e := json.Marshal(result)
		if e != nil {
			return apiv1.ProfileCreateResult{}, e
		}
		if _, err = tx.Exec(`INSERT INTO device_profile_replays(tenant,key,body,expires) VALUES($1,$2,$3,$4)`, tenant, key, b, now.Add(24*time.Hour).UnixNano()); err != nil {
			return apiv1.ProfileCreateResult{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return apiv1.ProfileCreateResult{}, err
	}
	return result, nil
}

type profileScanner interface{ Scan(...any) error }

func scanDeviceProfile(row profileScanner) (apiv1.DeviceProfile, error) {
	var p apiv1.DeviceProfile
	var a, b, c, d, e []byte
	err := row.Scan(&p.ID, &p.Name, &a, &b, &c, &d, &e)
	p.Observations, p.Attributes, p.OnRegister, p.Timeseries, p.BootstrapTemplate = a, b, c, d, e
	return p, err
}
func (s *DeviceProfiles) Get(tenant, id string) (apiv1.DeviceProfile, bool) {
	p, err := scanDeviceProfile(s.db.QueryRow(`SELECT `+profileColumns+` FROM device_profiles WHERE tenant=$1 AND id=$2`, tenant, id))
	if err == sql.ErrNoRows {
		return apiv1.DeviceProfile{}, false
	}
	if err != nil {
		panic(fmt.Errorf("device profile get: %w", err))
	}
	return p, true
}
func (s *DeviceProfiles) List(tenant string) []apiv1.DeviceProfile {
	rows, err := s.db.Query(`SELECT `+profileColumns+` FROM device_profiles WHERE tenant=$1 ORDER BY id COLLATE "C"`, tenant)
	if err != nil {
		panic(fmt.Errorf("device profile list: %w", err))
	}
	defer rows.Close()
	out := []apiv1.DeviceProfile{}
	for rows.Next() {
		p, err := scanDeviceProfile(rows)
		if err != nil {
			panic(fmt.Errorf("device profile list: %w", err))
		}
		out = append(out, p)
	}
	if err = rows.Err(); err != nil {
		panic(fmt.Errorf("device profile list: %w", err))
	}
	return out
}
func (s *DeviceProfiles) Replace(tenant string, p apiv1.DeviceProfile) bool {
	r, err := s.db.Exec(`UPDATE device_profiles SET name=$3,observations=$4,attributes=$5,on_register=$6,timeseries=$7,bootstrap_template=$8 WHERE tenant=$1 AND id=$2`, profileArgs(tenant, p)...)
	return profileAffected(r, err, "replace")
}
func (s *DeviceProfiles) ReplaceIfMatch(tenant string, old, p apiv1.DeviceProfile) (bool, bool) {
	if old.ID == p.ID {
		args := append(profileArgs(tenant, p), old.Name, []byte(old.Observations), []byte(old.Attributes), []byte(old.OnRegister), []byte(old.Timeseries), []byte(old.BootstrapTemplate))
		r, err := s.db.Exec(`UPDATE device_profiles SET name=$3,observations=$4,attributes=$5,on_register=$6,timeseries=$7,bootstrap_template=$8 WHERE tenant=$1 AND id=$2 AND name=$9 AND observations IS NOT DISTINCT FROM $10 AND attributes IS NOT DISTINCT FROM $11 AND on_register IS NOT DISTINCT FROM $12 AND timeseries IS NOT DISTINCT FROM $13 AND bootstrap_template IS NOT DISTINCT FROM $14`, args...)
		if profileAffected(r, err, "conditional replace") {
			return true, true
		}
	}
	_, found := s.Get(tenant, old.ID)
	return found, false
}
func (s *DeviceProfiles) Delete(tenant, id string) (bool, bool) {
	r, err := s.db.Exec(`DELETE FROM device_profiles WHERE tenant=$1 AND id=$2`, tenant, id)
	return profileAffected(r, err, "delete"), false
}
func profileAffected(r sql.Result, err error, op string) bool {
	if err != nil {
		panic(fmt.Errorf("device profile %s: %w", op, err))
	}
	n, err := r.RowsAffected()
	if err != nil {
		panic(fmt.Errorf("device profile %s: %w", op, err))
	}
	return n != 0
}

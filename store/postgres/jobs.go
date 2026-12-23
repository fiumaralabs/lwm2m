package postgres

import (
	"bytes"
	"database/sql"
	"encoding/gob"
	"fmt"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

// Jobs stores job definitions in the shared connection pool. Task execution is not yet implemented.
type Jobs struct{ db *sql.DB }

// Jobs returns the PostgreSQL job definitions store.
func (d *DB) Jobs() *Jobs { return &Jobs{db: d.db} }

type jobRecord struct {
	Job            apiv1.Job
	DevicesPresent bool
}

func decodeJob(payload []byte) apiv1.Job {
	var r jobRecord
	if err := gob.NewDecoder(bytes.NewReader(payload)).Decode(&r); err != nil {
		panic(fmt.Errorf("jobs decode: %w", err))
	}
	if r.DevicesPresent && r.Job.Target.Devices == nil {
		r.Job.Target.Devices = []string{}
	}
	return r.Job
}

// Create validates and persists a new scheduled job.
func (s *Jobs) Create(tenant string, job apiv1.Job) error {
	if err := apiv1.ValidateJob(job); err != nil {
		return err
	}
	job.Status = "scheduled"
	job.Counts = apiv1.JobCounts{}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(jobRecord{Job: job, DevicesPresent: job.Target.Devices != nil}); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO jobs(tenant,id,payload) VALUES($1,$2,$3)`, tenant, job.ID, buf.Bytes())
	return err
}

// Get returns a tenant-scoped job definition.
func (s *Jobs) Get(tenant, id string) (apiv1.Job, bool) {
	var payload []byte
	err := s.db.QueryRow(`SELECT payload FROM jobs WHERE tenant=$1 AND id=$2`, tenant, id).Scan(&payload)
	if err == sql.ErrNoRows {
		return apiv1.Job{}, false
	}
	if err != nil {
		panic(fmt.Errorf("jobs get: %w", err))
	}
	return decodeJob(payload), true
}

// List returns job definitions in ID order for the specified tenant.
func (s *Jobs) List(tenant string) []apiv1.Job {
	rows, err := s.db.Query(`SELECT payload FROM jobs WHERE tenant=$1 ORDER BY id`, tenant)
	if err != nil {
		panic(fmt.Errorf("jobs list: %w", err))
	}
	defer rows.Close()
	jobs := []apiv1.Job{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			panic(fmt.Errorf("jobs scan: %w", err))
		}
		jobs = append(jobs, decodeJob(payload))
	}
	if err := rows.Err(); err != nil {
		panic(fmt.Errorf("jobs list: %w", err))
	}
	return jobs
}

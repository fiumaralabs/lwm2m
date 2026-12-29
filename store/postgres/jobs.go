package postgres

import (
	"bytes"
	"database/sql"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

// Jobs stores jobs and tasks in the shared connection pool.
type Jobs struct{ db *sql.DB }

var _ apiv1.JobStore = (*Jobs)(nil)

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
	return s.withCounts(tenant, decodeJob(payload)), true
}

// List returns job definitions in ID order for the specified tenant.
func (s *Jobs) List(tenant string) []apiv1.Job {
	rows, err := s.db.Query(`SELECT payload FROM jobs WHERE tenant=$1 ORDER BY id`, tenant)
	if err != nil {
		panic(fmt.Errorf("jobs list: %w", err))
	}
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
	if err := rows.Close(); err != nil {
		panic(err)
	}
	for i := range jobs {
		jobs[i] = s.withCounts(tenant, jobs[i])
	}
	return jobs
}

func (s *Jobs) withCounts(tenant string, job apiv1.Job) apiv1.Job {
	job.Counts = apiv1.JobCounts{}
	for _, task := range s.ListTasks(tenant, job.ID, "") {
		job.Counts.Total++
		switch task.Status {
		case "pending":
			job.Counts.Pending++
		case "dispatching", "running":
			job.Counts.Running++
		case "succeeded":
			job.Counts.Succeeded++
		case "failed":
			job.Counts.Failed++
		case "expired":
			job.Counts.Expired++
		case "cancelled":
			job.Counts.Cancelled++
		}
	}
	return job
}

var _ apiv1.JobReplayStore = (*Jobs)(nil)

func (s *Jobs) ReplayCreate(tenant, key string) (apiv1.JobCreateResult, bool) {
	result, found, err := s.ReplayJob(tenant, key)
	failJobs(err)
	return result, found
}

func (s *Jobs) CreateResult(tenant, key string, result apiv1.JobCreateResult) (apiv1.JobCreateResult, error) {
	return s.CreateJobResult(tenant, key, result)
}

func (s *Jobs) ReplayJob(tenant, key string) (apiv1.JobCreateResult, bool, error) {
	var result apiv1.JobCreateResult
	if key == "" {
		return result, false, nil
	}
	var data []byte
	err := s.db.QueryRow(`SELECT body FROM job_replays WHERE tenant=$1 AND key=$2 AND expires>$3`, tenant, key, time.Now().UnixNano()).Scan(&data)
	if err == sql.ErrNoRows {
		return result, false, nil
	}
	if err != nil {
		return result, false, err
	}
	err = json.Unmarshal(data, &result)
	return result, err == nil, err
}

func (s *Jobs) CreateJobResult(tenant, key string, result apiv1.JobCreateResult) (apiv1.JobCreateResult, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return apiv1.JobCreateResult{}, err
	}
	defer tx.Rollback()
	if key != "" {
		// Serialize first writers, including when the row does not exist yet.
		if _, err = tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, fmt.Sprintf("job-replay:%d:%s%s", len(tenant), tenant, key)); err != nil {
			return apiv1.JobCreateResult{}, err
		}
		now := time.Now().UnixNano()
		if _, err = tx.Exec(`DELETE FROM job_replays WHERE tenant=$1 AND key=$2 AND expires<=$3`, tenant, key, now); err != nil {
			return apiv1.JobCreateResult{}, err
		}
		var data []byte
		err = tx.QueryRow(`SELECT body FROM job_replays WHERE tenant=$1 AND key=$2`, tenant, key).Scan(&data)
		if err == nil {
			var stored apiv1.JobCreateResult
			err = json.Unmarshal(data, &stored)
			return stored, err
		}
		if err != sql.ErrNoRows {
			return apiv1.JobCreateResult{}, err
		}
	}
	if result.Job != nil {
		job := *result.Job
		if err = apiv1.ValidateJob(job); err != nil {
			return apiv1.JobCreateResult{}, err
		}
		job.Status = "scheduled"
		job.Counts = apiv1.JobCounts{}
		data, e := encodeJob(job)
		if e != nil {
			return apiv1.JobCreateResult{}, e
		}
		if _, err = tx.Exec(`INSERT INTO jobs(tenant,id,payload) VALUES($1,$2,$3)`, tenant, job.ID, data); err != nil {
			return apiv1.JobCreateResult{}, err
		}
		result.Job = &job
	}
	if key != "" {
		data, e := json.Marshal(result)
		if e != nil {
			return apiv1.JobCreateResult{}, e
		}
		if _, err = tx.Exec(`INSERT INTO job_replays(tenant,key,body,expires) VALUES($1,$2,$3,$4)`, tenant, key, data, time.Now().Add(24*time.Hour).UnixNano()); err != nil {
			return apiv1.JobCreateResult{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return apiv1.JobCreateResult{}, err
	}
	return result, nil
}

func failJobs(err error) {
	if err != nil {
		panic(fmt.Errorf("jobs: %w", err))
	}
}
func encodeJob(job apiv1.Job) ([]byte, error) {
	var b bytes.Buffer
	err := gob.NewEncoder(&b).Encode(jobRecord{Job: job, DevicesPresent: job.Target.Devices != nil})
	return b.Bytes(), err
}
func encodeTask(task apiv1.JobTask) ([]byte, error) {
	var b bytes.Buffer
	err := gob.NewEncoder(&b).Encode(task)
	return b.Bytes(), err
}
func decodeTask(data []byte) apiv1.JobTask {
	var task apiv1.JobTask
	failJobs(gob.NewDecoder(bytes.NewReader(data)).Decode(&task))
	return task
}

func (s *Jobs) ListTasks(tenant, id, status string) []apiv1.JobTask {
	rows, err := s.db.Query(`SELECT payload FROM job_tasks WHERE tenant=$1 AND job_id=$2 ORDER BY device`, tenant, id)
	failJobs(err)
	defer rows.Close()
	out := []apiv1.JobTask{}
	for rows.Next() {
		var data []byte
		failJobs(rows.Scan(&data))
		task := decodeTask(data)
		if status == "" || task.Status == status {
			out = append(out, task)
		}
	}
	failJobs(rows.Err())
	return out
}

func (s *Jobs) PutTask(tenant, id string, task apiv1.JobTask) bool {
	if task.Device == "" || task.ClaimToken != "" {
		return false
	}
	switch task.Status {
	case "pending", "dispatching", "running", "succeeded", "failed", "expired", "cancelled":
	default:
		return false
	}
	tx, err := s.db.Begin()
	failJobs(err)
	defer tx.Rollback()
	var data []byte
	err = tx.QueryRow(`SELECT payload FROM jobs WHERE tenant=$1 AND id=$2 FOR UPDATE`, tenant, id).Scan(&data)
	if err == sql.ErrNoRows {
		return false
	}
	failJobs(err)
	if task.Status == "pending" && decodeJob(data).Status == "cancelled" {
		task.Status = "cancelled"
	}
	data, err = encodeTask(task)
	failJobs(err)
	_, err = tx.Exec(`INSERT INTO job_tasks(tenant,job_id,device,payload) VALUES($1,$2,$3,$4) ON CONFLICT(tenant,job_id,device) DO UPDATE SET payload=excluded.payload`, tenant, id, task.Device, data)
	failJobs(err)
	failJobs(tx.Commit())
	return true
}

func transition(from, to string) bool {
	if to == "cancelled" {
		return from == "scheduled" || from == "running" || from == "paused"
	}
	switch from {
	case "scheduled":
		return to == "running"
	case "running":
		return to == "paused" || to == "succeeded" || to == "completed_with_failures"
	case "paused":
		return to == "running"
	}
	return false
}

func (s *Jobs) UpdateStatus(tenant, id, status string) bool {
	tx, err := s.db.Begin()
	failJobs(err)
	defer tx.Rollback()
	var data []byte
	err = tx.QueryRow(`SELECT payload FROM jobs WHERE tenant=$1 AND id=$2 FOR UPDATE`, tenant, id).Scan(&data)
	if err == sql.ErrNoRows {
		return false
	}
	failJobs(err)
	job := decodeJob(data)
	if !transition(job.Status, status) {
		return false
	}
	now := time.Now().UTC()
	if status == "running" && job.StartedAt == nil {
		job.StartedAt = &now
	}
	if status == "cancelled" || status == "succeeded" || status == "completed_with_failures" {
		job.CompletedAt = &now
	}
	job.Status = status
	if status == "cancelled" {
		rows, err := tx.Query(`SELECT payload FROM job_tasks WHERE tenant=$1 AND job_id=$2`, tenant, id)
		failJobs(err)
		var pending []apiv1.JobTask
		for rows.Next() {
			var b []byte
			failJobs(rows.Scan(&b))
			task := decodeTask(b)
			if task.Status == "pending" {
				task.Status = "cancelled"
				pending = append(pending, task)
			}
		}
		failJobs(rows.Err())
		failJobs(rows.Close())
		for _, task := range pending {
			b, err := encodeTask(task)
			failJobs(err)
			_, err = tx.Exec(`UPDATE job_tasks SET payload=$1 WHERE tenant=$2 AND job_id=$3 AND device=$4`, b, tenant, id, task.Device)
			failJobs(err)
		}
	}
	data, err = encodeJob(job)
	failJobs(err)
	_, err = tx.Exec(`UPDATE jobs SET payload=$1 WHERE tenant=$2 AND id=$3`, data, tenant, id)
	failJobs(err)
	failJobs(tx.Commit())
	return true
}

func (s *Jobs) JobTenants() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT tenant FROM jobs ORDER BY tenant`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tenants []string
	for rows.Next() {
		var tenant string
		if err := rows.Scan(&tenant); err != nil {
			return nil, err
		}
		tenants = append(tenants, tenant)
	}
	return tenants, rows.Err()
}

func (s *Jobs) StartJob(tenant, id string, devices []string, now time.Time) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var data []byte
	err = tx.QueryRow(`SELECT payload FROM jobs WHERE tenant=$1 AND id=$2 FOR UPDATE`, tenant, id).Scan(&data)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	job := decodeJob(data)
	if job.Status != "scheduled" || (job.Rollout.StartAt != nil && job.Rollout.StartAt.After(now)) {
		return false, nil
	}
	var count int
	if err = tx.QueryRow(`SELECT count(*) FROM job_tasks WHERE tenant=$1 AND job_id=$2`, tenant, id).Scan(&count); err != nil {
		return false, err
	}
	if count != 0 {
		return false, errors.New("job already has tasks")
	}
	for _, device := range devices {
		if device == "" {
			return false, errors.New("empty endpoint")
		}
		data, err = encodeTask(apiv1.JobTask{Device: device, Status: "pending"})
		if err != nil {
			return false, err
		}
		if _, err = tx.Exec(`INSERT INTO job_tasks(tenant,job_id,device,payload) VALUES($1,$2,$3,$4)`, tenant, id, device, data); err != nil {
			return false, err
		}
	}
	job.Status = "running"
	job.StartedAt = &now
	data, err = encodeJob(job)
	if err != nil {
		return false, err
	}
	if _, err = tx.Exec(`UPDATE jobs SET payload=$1 WHERE tenant=$2 AND id=$3`, data, tenant, id); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

package postgres

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/operations"
)

// Jobs stores jobs and tasks in the shared connection pool.
type Jobs struct {
	db    *sql.DB
	clock func() time.Time
}

func (s *Jobs) WithClock(clock func() time.Time) *Jobs { return &Jobs{db: s.db, clock: clock} }
func (s *Jobs) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

const jobClaimTTL = 5 * time.Minute

// ClaimTasks serializes rollout slot allocation with job status changes.
func (s *Jobs) ClaimTasks(tenant, id string) ([]apiv1.JobTask, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var data []byte
	err = tx.QueryRow(`SELECT payload FROM jobs WHERE tenant=$1 AND id=$2 FOR UPDATE`, tenant, id).Scan(&data)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	job := decodeJob(data)
	if job.Status != "running" {
		return nil, nil
	}
	rows, err := tx.Query(`SELECT payload FROM job_tasks WHERE tenant=$1 AND job_id=$2 ORDER BY device`, tenant, id)
	if err != nil {
		return nil, err
	}
	available := job.Rollout.MaxConcurrent
	var pending []apiv1.JobTask
	for rows.Next() {
		if err = rows.Scan(&data); err != nil {
			break
		}
		task := decodeTask(data)
		switch task.Status {
		case "dispatching", "running":
			available--
		case "pending":
			pending = append(pending, task)
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	var claimed []apiv1.JobTask
	for _, task := range pending {
		if available <= 0 {
			break
		}
		var token [16]byte
		if _, err = rand.Read(token[:]); err != nil {
			return nil, err
		}
		task.ClaimToken = hex.EncodeToString(token[:])
		task.Status = "dispatching"
		data, err = encodeTask(task)
		if err != nil {
			return nil, err
		}
		if _, err = tx.Exec(`UPDATE job_tasks SET payload=$1 WHERE tenant=$2 AND job_id=$3 AND device=$4`, data, tenant, id, task.Device); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(`INSERT INTO job_claim_leases(tenant,job_id,device,owner,expires_at) VALUES($1,$2,$3,$4,$5) ON CONFLICT(tenant,job_id,device) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at`, tenant, id, task.Device, task.ClaimToken, s.now().Add(jobClaimTTL).UnixNano()); err != nil {
			return nil, err
		}
		claimed = append(claimed, task)
		available--
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return claimed, nil
}

func (s *Jobs) RenewJobClaims(ctx context.Context, tenant, job string, tasks []apiv1.JobTask) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var data []byte
	if err = tx.QueryRowContext(ctx, `SELECT payload FROM jobs WHERE tenant=$1 AND id=$2 FOR UPDATE`, tenant, job).Scan(&data); err != nil {
		return err
	}
	now := s.now()
	for _, task := range tasks {
		if task.ClaimToken == "" {
			continue
		}
		r, err := tx.ExecContext(ctx, `UPDATE job_claim_leases SET expires_at=$1 WHERE tenant=$2 AND job_id=$3 AND device=$4 AND owner=$5 AND expires_at>$6`, now.Add(jobClaimTTL).UnixNano(), tenant, job, task.Device, task.ClaimToken, now.UnixNano())
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			continue
		}
		err = tx.QueryRowContext(ctx, `SELECT payload FROM job_tasks WHERE tenant=$1 AND job_id=$2 AND device=$3`, tenant, job, task.Device).Scan(&data)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == nil {
			current := decodeTask(data)
			if current.Status == "running" && current.Operation != "" {
				continue
			}
		}
		return errors.New("job claim lost")
	}
	return tx.Commit()
}

// RecoverJobClaims reconciles expired or legacy dispatch claims.
func (s *Jobs) RecoverJobClaims(ctx context.Context) error {
	_, err := s.RecoverJobClaimsCount(ctx)
	return err
}

func (s *Jobs) RecoverJobClaimsCount(ctx context.Context) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// All claim writers lock the parent job first, including operation creation.
	rows, err := tx.QueryContext(ctx, `SELECT tenant,id,payload FROM jobs ORDER BY tenant,id FOR UPDATE`)
	if err != nil {
		return 0, err
	}
	type jobRow struct {
		tenant, id string
		data       []byte
	}
	var jobs []jobRow
	for rows.Next() {
		var j jobRow
		if err = rows.Scan(&j.tenant, &j.id, &j.data); err != nil {
			break
		}
		jobs = append(jobs, j)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return 0, err
	}
	count := 0
	for _, j := range jobs {
		rows, err = tx.QueryContext(ctx, `SELECT t.payload FROM job_tasks t LEFT JOIN job_claim_leases l ON l.tenant=t.tenant AND l.job_id=t.job_id AND l.device=t.device WHERE t.tenant=$1 AND t.job_id=$2 AND (l.owner IS NULL OR l.expires_at <= $3)`, j.tenant, j.id, s.now().UnixNano())
		if err != nil {
			return 0, err
		}
		var tasks []apiv1.JobTask
		for rows.Next() {
			var data []byte
			if err = rows.Scan(&data); err != nil {
				break
			}
			task := decodeTask(data)
			if task.Status == "dispatching" {
				tasks = append(tasks, task)
			}
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return 0, err
		}
		for _, task := range tasks {
			opRows, e := tx.QueryContext(ctx, `SELECT body,COALESCE(job_step,0) FROM operations WHERE tenant=$1 AND device=$2`, j.tenant, task.Device)
			if e != nil {
				return 0, e
			}
			found := ""
			for opRows.Next() {
				var body string
				var step int
				var op operations.Operation
				if e = opRows.Scan(&body, &step); e != nil {
					break
				}
				if e = json.Unmarshal([]byte(body), &op); e != nil {
					break
				}
				if (task.Operation != "" && op.ID == task.Operation) || (op.Job != nil && *op.Job == j.id && step == task.Step) {
					if found != "" {
						e = fmt.Errorf("multiple operations for orphaned job %q device %q step %d", j.id, task.Device, task.Step)
						break
					}
					found = op.ID
				}
			}
			if e == nil {
				e = opRows.Err()
			}
			opRows.Close()
			if e != nil {
				return 0, e
			}
			if found != "" {
				task.Status, task.Operation = "running", found
			} else if decodeJob(j.data).Status == "cancelled" {
				task.Status, task.Operation = "cancelled", ""
			} else {
				task.Status, task.Operation = "pending", ""
			}
			task.ClaimToken = ""
			if _, err = tx.ExecContext(ctx, `DELETE FROM job_claim_leases WHERE tenant=$1 AND job_id=$2 AND device=$3`, j.tenant, j.id, task.Device); err != nil {
				return 0, err
			}
			data, e := encodeTask(task)
			if e != nil {
				return 0, e
			}
			if _, err = tx.ExecContext(ctx, `UPDATE job_tasks SET payload=$1 WHERE tenant=$2 AND job_id=$3 AND device=$4`, data, j.tenant, j.id, task.Device); err != nil {
				return 0, err
			}
			count++
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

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
	defer rows.Close() // A panic below must not keep the connection.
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
	if task.Device == "" {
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
	var owner string
	var expiry int64
	err = tx.QueryRow(`SELECT owner,expires_at FROM job_claim_leases WHERE tenant=$1 AND job_id=$2 AND device=$3`, tenant, id, task.Device).Scan(&owner, &expiry)
	if err != nil && err != sql.ErrNoRows {
		failJobs(err)
	}
	if err == nil && (task.ClaimToken != owner || expiry <= s.now().UnixNano()) {
		return false
	}
	if err == sql.ErrNoRows && task.ClaimToken != "" {
		return false
	}
	if err == nil && task.Status != "dispatching" {
		_, err = tx.Exec(`DELETE FROM job_claim_leases WHERE tenant=$1 AND job_id=$2 AND device=$3`, tenant, id, task.Device)
		failJobs(err)
		task.ClaimToken = ""
	}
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

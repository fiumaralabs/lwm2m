package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store"
)

// StartJobSnapshot resolves a tenant's device view and starts the job atomically.
func (s *Jobs) StartJobSnapshot(ctx context.Context, devices store.Devices, tenant, id string, now time.Time) (bool, error) {
	d, ok := devices.(*Devices)
	if !ok || d == nil || d.db != s.db {
		return false, errors.New("job and device stores must share a database")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var data []byte
	err = tx.QueryRowContext(ctx, `SELECT payload FROM jobs WHERE tenant=$1 AND id=$2 FOR UPDATE`, tenant, id).Scan(&data)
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
	rows, err := tx.QueryContext(ctx, `SELECT payload FROM devices WHERE tenant=$1 ORDER BY endpoint`, tenant)
	if err != nil {
		return false, err
	}
	var view []store.Device
	for rows.Next() {
		var payload []byte
		var device store.Device
		if err = rows.Scan(&payload); err == nil {
			err = json.Unmarshal(payload, &device)
		}
		if err != nil {
			rows.Close()
			return false, err
		}
		view = append(view, device)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	endpoints, err := apiv1.MatchJobTarget(ctx, view, job.Target)
	if err != nil {
		return false, err
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM job_tasks WHERE tenant=$1 AND job_id=$2`, tenant, id).Scan(&count); err != nil {
		return false, err
	}
	if count != 0 {
		return false, errors.New("job already has tasks")
	}
	for _, endpoint := range endpoints {
		if endpoint == "" {
			return false, errors.New("empty endpoint")
		}
		data, err = encodeTask(apiv1.JobTask{Device: endpoint, Status: "pending"})
		if err != nil {
			return false, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO job_tasks(tenant,job_id,device,payload) VALUES($1,$2,$3,$4)`, tenant, id, endpoint, data); err != nil {
			return false, err
		}
	}
	job.Status = "running"
	job.StartedAt = &now
	data, err = encodeJob(job)
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE jobs SET payload=$1 WHERE tenant=$2 AND id=$3`, data, tenant, id); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

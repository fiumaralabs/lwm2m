package sqlite

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

// ClaimTasks reserves rollout slots while holding the SQLite write lock.
func (s *Jobs) ClaimTasks(tenant, id string) ([]apiv1.JobTask, error) {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return nil, err
	}
	defer conn.ExecContext(ctx, "ROLLBACK")
	var b []byte
	err = conn.QueryRowContext(ctx, `SELECT payload FROM jobs WHERE tenant=? AND id=?`, tenant, id).Scan(&b)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	job := decodeJob(b)
	if job.Status != "running" {
		return nil, nil
	}
	rows, err := conn.QueryContext(ctx, `SELECT payload FROM job_tasks WHERE tenant=? AND job_id=? ORDER BY device`, tenant, id)
	if err != nil {
		return nil, err
	}
	available := job.Rollout.MaxConcurrent
	var pending []apiv1.JobTask
	for rows.Next() {
		if err = rows.Scan(&b); err != nil {
			rows.Close()
			return nil, err
		}
		var task apiv1.JobTask
		if err = gob.NewDecoder(bytes.NewReader(b)).Decode(&task); err != nil {
			rows.Close()
			return nil, err
		}
		switch task.Status {
		case "running", "dispatching":
			available--
		case "pending":
			pending = append(pending, task)
		}
	}
	err = rows.Err()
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
		if _, err = conn.ExecContext(ctx, `INSERT INTO job_claim_leases(tenant,job_id,device,owner,expires_at) VALUES(?,?,?,?,?) ON CONFLICT(tenant,job_id,device) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at`, tenant, id, task.Device, task.ClaimToken, s.now().Add(jobClaimTTL).UnixNano()); err != nil {
			return nil, err
		}
		task.Status = "dispatching"
		var buf bytes.Buffer
		if err = gob.NewEncoder(&buf).Encode(task); err != nil {
			return nil, err
		}
		if _, err = conn.ExecContext(ctx, `UPDATE job_tasks SET payload=? WHERE tenant=? AND job_id=? AND device=?`, buf.Bytes(), tenant, id, task.Device); err != nil {
			return nil, err
		}
		claimed = append(claimed, task)
		available--
	}
	if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
		return nil, err
	}
	return claimed, nil
}

// jobClaimTTL bounds the time an abandoned dispatch can occupy a rollout slot.
const jobClaimTTL = 5 * time.Minute

// RenewJobClaims extends only still-live claims owned by this dispatch batch.
func (s *Jobs) RenewJobClaims(ctx context.Context, tenant, job string, tasks []apiv1.JobTask) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer conn.ExecContext(ctx, "ROLLBACK")
	now := s.now()
	for _, task := range tasks {
		if task.ClaimToken == "" {
			continue
		}
		result, err := conn.ExecContext(ctx, `UPDATE job_claim_leases SET expires_at=? WHERE tenant=? AND job_id=? AND device=? AND owner=? AND expires_at>?`, now.Add(jobClaimTTL).UnixNano(), tenant, job, task.Device, task.ClaimToken, now.UnixNano())
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			var payload []byte
			err := conn.QueryRowContext(ctx, `SELECT payload FROM job_tasks WHERE tenant=? AND job_id=? AND device=?`, tenant, job, task.Device).Scan(&payload)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			if err == nil {
				var current apiv1.JobTask
				if err := gob.NewDecoder(bytes.NewReader(payload)).Decode(&current); err != nil {
					return err
				}
				if current.Status == "running" && current.Operation != "" {
					continue
				}
			}
			return errors.New("job claim lost")
		}
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	return err
}

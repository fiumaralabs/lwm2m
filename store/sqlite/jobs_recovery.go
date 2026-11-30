package sqlite

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"fmt"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/operations"
)

// RecoverJobClaims reconciles expired or legacy claims left by a stopped runner.
func (s *Jobs) RecoverJobClaims(ctx context.Context) error {
	_, err := s.RecoverJobClaimsCount(ctx)
	return err
}

// RecoverJobClaimsCount reports committed reconciliations so a runner can be woken.
func (s *Jobs) RecoverJobClaimsCount(ctx context.Context) (int, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return 0, err
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")
	rows, err := conn.QueryContext(ctx, `SELECT t.tenant,t.job_id,t.payload,j.payload FROM job_tasks t JOIN jobs j ON j.tenant=t.tenant AND j.id=t.job_id LEFT JOIN job_claim_leases l ON l.tenant=t.tenant AND l.job_id=t.job_id AND l.device=t.device WHERE l.owner IS NULL OR l.expires_at <= ?`, s.now().UnixNano())
	if err != nil {
		return 0, err
	}
	type claim struct {
		tenant, job string
		task        apiv1.JobTask
		cancelled   bool
	}
	var claims []claim
	for rows.Next() {
		var c claim
		var taskData, jobData []byte
		if err = rows.Scan(&c.tenant, &c.job, &taskData, &jobData); err != nil {
			break
		}
		if err = gob.NewDecoder(bytes.NewReader(taskData)).Decode(&c.task); err != nil {
			break
		}
		if c.task.Status == "dispatching" {
			c.cancelled = decodeJob(jobData).Status == "cancelled"
			claims = append(claims, c)
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return 0, err
	}
	for _, c := range claims {
		opRows, err := conn.QueryContext(ctx, `SELECT body, COALESCE((SELECT step FROM operation_job_steps js WHERE js.tenant=operations.tenant AND js.operation_id=operations.id),0) FROM operations WHERE tenant=? AND device=?`, c.tenant, c.task.Device)
		if err != nil {
			return 0, err
		}
		var found string
		for opRows.Next() {
			var body string
			var step int
			var op operations.Operation
			if err = opRows.Scan(&body, &step); err != nil {
				break
			}
			if err = json.Unmarshal([]byte(body), &op); err != nil {
				break
			}
			if (c.task.Operation != "" && op.ID == c.task.Operation) || (op.Job != nil && *op.Job == c.job && step == c.task.Step) {
				if found != "" {
					// Decision #2: preserve fail-closed recovery, including legacy untagged step 0 operations.
					err = fmt.Errorf("multiple operations for orphaned job %q device %q step %d", c.job, c.task.Device, c.task.Step)
					break
				}
				found = op.ID
			}
		}
		if err == nil {
			err = opRows.Err()
		}
		opRows.Close()
		if err != nil {
			return 0, err
		}
		if found != "" {
			c.task.Status, c.task.Operation = "running", found
		} else if c.cancelled {
			c.task.Status, c.task.Operation = "cancelled", ""
		} else {
			c.task.Status, c.task.Operation = "pending", ""
		}
		c.task.ClaimToken = ""
		if _, err = conn.ExecContext(ctx, `DELETE FROM job_claim_leases WHERE tenant=? AND job_id=? AND device=?`, c.tenant, c.job, c.task.Device); err != nil {
			return 0, err
		}
		var b bytes.Buffer
		if err = gob.NewEncoder(&b).Encode(c.task); err != nil {
			return 0, err
		}
		if _, err = conn.ExecContext(ctx, `UPDATE job_tasks SET payload=? WHERE tenant=? AND job_id=? AND device=?`, b.Bytes(), c.tenant, c.job, c.task.Device); err != nil {
			return 0, err
		}
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	if err != nil {
		return 0, err
	}
	return len(claims), nil
}

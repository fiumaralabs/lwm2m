package postgres_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestJobReplaysContract(t *testing.T) {
	storetest.JobReplays(t, func(t *testing.T) (apiv1.JobStore, apiv1.JobReplayStore, func(string, string, time.Duration)) {
		dsn := testDSN(t)
		db, err := postgres.OpenDB(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		raw, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { raw.Close() })
		jobs := db.Jobs()
		replay, ok := any(jobs).(apiv1.JobReplayStore)
		if !ok {
			t.Fatal("missing JobReplayStore")
		}
		return jobs, replay, func(tenant, key string, age time.Duration) {
			t.Helper()
			if _, err := raw.Exec(`UPDATE job_replays SET expires=expires-$1 WHERE tenant=$2 AND key=$3`, int64(age), tenant, key); err != nil {
				t.Fatal(err)
			}
		}
	})
}

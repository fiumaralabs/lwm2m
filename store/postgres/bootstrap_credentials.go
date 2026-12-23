package postgres

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/jackc/pgx/v5/pgconn"
)

// BootstrapCredentials stores bootstrap credentials using the shared pool.
// Database failures panic because the interface does not return errors.
type BootstrapCredentials struct{ db *sql.DB }

var _ apiv1.BootstrapCredentialStore = (*BootstrapCredentials)(nil)

// BootstrapCredentials returns a credential store using the shared pool.
func (d *DB) BootstrapCredentials() apiv1.BootstrapCredentialStore {
	return &BootstrapCredentials{db: d.db}
}

func (s *BootstrapCredentials) Get(tenant, endpoint string) (apiv1.BootstrapCredential, bool) {
	var c apiv1.BootstrapCredential
	var updated string
	err := s.db.QueryRow(`SELECT identity, key, updated_at FROM bootstrap_credentials WHERE tenant=$1 AND endpoint=$2`, tenant, endpoint).Scan(&c.Identity, &c.Key, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return apiv1.BootstrapCredential{}, false
	}
	if err != nil {
		panic(fmt.Errorf("bootstrap credential get: %w", err))
	}
	c.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		panic(fmt.Errorf("bootstrap credential timestamp: %w", err))
	}
	return c, true
}

func (s *BootstrapCredentials) Put(tenant, endpoint string, c apiv1.BootstrapCredential) (bool, bool) {
	var inserted bool
	err := s.db.QueryRow(`INSERT INTO bootstrap_credentials (tenant, endpoint, identity, key, updated_at)
 VALUES ($1,$2,$3,$4,$5) ON CONFLICT (tenant, endpoint) DO UPDATE
 SET identity=EXCLUDED.identity, key=EXCLUDED.key, updated_at=EXCLUDED.updated_at
 RETURNING (xmax = 0)`, tenant, endpoint, c.Identity, c.Key, time.Now().UTC().Format(time.RFC3339Nano)).Scan(&inserted)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "bootstrap_credentials_identity_unique" {
		return false, true
	}
	if err != nil {
		panic(fmt.Errorf("bootstrap credential put: %w", err))
	}
	return !inserted, false
}

func (s *BootstrapCredentials) Delete(tenant, endpoint string) bool {
	result, err := s.db.Exec(`DELETE FROM bootstrap_credentials WHERE tenant=$1 AND endpoint=$2`, tenant, endpoint)
	if err != nil {
		panic(fmt.Errorf("bootstrap credential delete: %w", err))
	}
	n, err := result.RowsAffected()
	if err != nil {
		panic(fmt.Errorf("bootstrap credential delete: %w", err))
	}
	return n != 0
}

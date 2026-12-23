package postgres

import (
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/model"
)

// Models shares the DB pool. Failures panic because ModelStore has no error return.
type Models struct{ db *sql.DB }

var _ apiv1.ModelStore = (*Models)(nil)

// Models returns a model store using the shared connection pool.
func (d *DB) Models() *Models { return &Models{db: d.db} }

func (s *Models) List(tenant string) []*model.Object {
	rows, err := s.db.Query("SELECT payload FROM models WHERE tenant=$1", tenant)
	if err != nil {
		panic(fmt.Errorf("models list: %w", err))
	}
	defer rows.Close()
	var result []*model.Object
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			panic(fmt.Errorf("models scan: %w", err))
		}
		var obj model.Object
		if err := json.Unmarshal([]byte(payload), &obj); err != nil {
			panic(fmt.Errorf("models decode: %w", err))
		}
		result = append(result, &obj)
	}
	if err := rows.Err(); err != nil {
		panic(fmt.Errorf("models list: %w", err))
	}
	return result
}

func (s *Models) Put(tenant string, object *model.Object) {
	payload, err := json.Marshal(object)
	if err != nil {
		panic(fmt.Errorf("models encode: %w", err))
	}
	_, err = s.db.Exec(`INSERT INTO models(tenant,object_id,major,minor,payload) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(tenant,object_id,major,minor) DO UPDATE SET payload=excluded.payload`, tenant, object.ID, object.Version.Major, object.Version.Minor, string(payload))
	if err != nil {
		panic(fmt.Errorf("models put: %w", err))
	}
}

func (s *Models) Delete(tenant string, id uint16, version model.Version) bool {
	result, err := s.db.Exec("DELETE FROM models WHERE tenant=$1 AND object_id=$2 AND major=$3 AND minor=$4", tenant, id, version.Major, version.Minor)
	if err != nil {
		panic(fmt.Errorf("models delete: %w", err))
	}
	count, err := result.RowsAffected()
	if err != nil {
		panic(fmt.Errorf("models delete: %w", err))
	}
	return count != 0
}

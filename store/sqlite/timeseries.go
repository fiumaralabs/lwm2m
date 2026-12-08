package sqlite

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
)

//go:embed 042_timeseries_receipt_key.sql
var timeSeriesReceiptKeyMigration string

func migrateTimeSeriesReceiptKey(tx *sql.Tx) error {
	rows, err := tx.Query("PRAGMA table_info(timeseries_points)")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var def any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &def, &pk); err != nil {
			rows.Close()
			return err
		}
		found = found || name == "receipt_key"
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !found {
		_, err = tx.Exec(timeSeriesReceiptKeyMigration)
	}
	return err
}

// TimeSeries shares its owning Devices store's connection and lifetime.
type TimeSeries struct{ db *sql.DB }

var _ apiv1.TimeSeriesStore = (*TimeSeries)(nil)

func (s *Devices) TimeSeries() *TimeSeries { return &TimeSeries{db: s.db} }

func (s *TimeSeries) PruneTimeSeries(tenant, endpoint string, before time.Time) error {
	_, err := s.db.Exec(`DELETE FROM timeseries_points WHERE tenant=? AND endpoint=? AND (seconds,nanos)<(?,?)`, tenant, endpoint, before.Unix(), before.Nanosecond())
	return err
}

func seriesPath(path string) (string, error) {
	p, err := lwm2m.ParsePath(path)
	if err != nil || (!p.IsResource() && !p.IsResourceInstance()) {
		return "", fmt.Errorf("invalid resource path")
	}
	return p.String(), nil
}

var seriesTypes = map[string]reflect.Type{
	"bool": reflect.TypeOf(false), "int": reflect.TypeOf(int(0)), "int8": reflect.TypeOf(int8(0)), "int16": reflect.TypeOf(int16(0)), "int32": reflect.TypeOf(int32(0)), "int64": reflect.TypeOf(int64(0)),
	"uint": reflect.TypeOf(uint(0)), "uint8": reflect.TypeOf(uint8(0)), "uint16": reflect.TypeOf(uint16(0)), "uint32": reflect.TypeOf(uint32(0)), "uint64": reflect.TypeOf(uint64(0)), "float32": reflect.TypeOf(float32(0)), "float64": reflect.TypeOf(float64(0)),
}

func (s *TimeSeries) Append(tenant, endpoint, path string, t time.Time, value any) error {
	_, err := s.AppendReceipt(tenant, endpoint, path, "", t, value)
	return err
}

// AppendReceipt reports whether an existing receipt already recorded this path.
func (s *TimeSeries) AppendReceipt(tenant, endpoint, path, receipt string, t time.Time, value any) (bool, error) {
	path, err := seriesPath(path)
	if err != nil {
		return false, err
	}
	typ := reflect.TypeOf(value)
	if typ == nil || seriesTypes[typ.String()] != typ {
		return false, fmt.Errorf("value must be numeric or boolean")
	}
	data, err := json.Marshal(value)
	if err != nil {
		return false, fmt.Errorf("invalid value: %w", err)
	}
	var key any
	if receipt != "" {
		key = receipt
	}
	result, err := s.db.Exec(`INSERT INTO timeseries_points(tenant,endpoint,path,seconds,nanos,value_type,value,receipt_key) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(tenant,endpoint,path,receipt_key) WHERE receipt_key IS NOT NULL DO NOTHING`, tenant, endpoint, path, t.Unix(), t.Nanosecond(), typ.String(), string(data), key)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 0, err
}

func (s *TimeSeries) Query(tenant, endpoint, path string, from, to time.Time) ([]apiv1.TimeSeriesPoint, error) {
	path, err := seriesPath(path)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT seconds,nanos,value_type,value FROM timeseries_points
 WHERE tenant=? AND endpoint=? AND path=? AND (seconds,nanos)>=(?,?) AND (seconds,nanos)<=(?,?)
 ORDER BY seconds,nanos,sequence`, tenant, endpoint, path, from.Unix(), from.Nanosecond(), to.Unix(), to.Nanosecond())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []apiv1.TimeSeriesPoint{}
	for rows.Next() {
		var seconds int64
		var nanos int
		var kind, raw string
		if err = rows.Scan(&seconds, &nanos, &kind, &raw); err != nil {
			return nil, err
		}
		typ, ok := seriesTypes[kind]
		if !ok {
			return nil, fmt.Errorf("unknown time series value type %q", kind)
		}
		value := reflect.New(typ)
		if err = json.Unmarshal([]byte(raw), value.Interface()); err != nil {
			return nil, fmt.Errorf("invalid time series value: %w", err)
		}
		points = append(points, apiv1.TimeSeriesPoint{T: time.Unix(seconds, int64(nanos)).UTC(), V: value.Elem().Interface()})
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return points, nil
}

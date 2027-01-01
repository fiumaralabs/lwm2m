package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
)

// TimeSeries stores typed history using its owning DB's pool.
type TimeSeries struct{ db *pool }

var _ apiv1.TimeSeriesStore = (*TimeSeries)(nil)

// TimeSeries returns a history store using the shared connection pool.
func (d *DB) TimeSeries() *TimeSeries { return &TimeSeries{db: d.db} }

var seriesTypes = map[string]reflect.Type{
	"bool": reflect.TypeOf(false), "int": reflect.TypeOf(int(0)), "int8": reflect.TypeOf(int8(0)), "int16": reflect.TypeOf(int16(0)), "int32": reflect.TypeOf(int32(0)), "int64": reflect.TypeOf(int64(0)),
	"uint": reflect.TypeOf(uint(0)), "uint8": reflect.TypeOf(uint8(0)), "uint16": reflect.TypeOf(uint16(0)), "uint32": reflect.TypeOf(uint32(0)), "uint64": reflect.TypeOf(uint64(0)), "float32": reflect.TypeOf(float32(0)), "float64": reflect.TypeOf(float64(0)),
}

func seriesPath(path string) (string, error) {
	p, err := lwm2m.ParsePath(path)
	if err != nil || (!p.IsResource() && !p.IsResourceInstance()) {
		return "", fmt.Errorf("invalid resource path")
	}
	return p.String(), nil
}

func (s *TimeSeries) Append(tenant, endpoint, path string, at time.Time, value any) error {
	_, err := s.AppendReceipt(tenant, endpoint, path, "", at, value)
	return err
}

// AppendReceipt reports whether an existing receipt already recorded this path.
func (s *TimeSeries) AppendReceipt(tenant, endpoint, path, receipt string, at time.Time, value any) (bool, error) {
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
	result, err := s.db.Exec(`INSERT INTO timeseries_points(tenant,endpoint,path,seconds,nanos,value_type,value,receipt_key) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(tenant,endpoint,path,receipt_key) WHERE receipt_key IS NOT NULL DO NOTHING`, tenant, endpoint, path, at.Unix(), at.Nanosecond(), typ.String(), string(data), key)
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
	rows, err := s.db.Query(`SELECT seconds,nanos,value_type,value FROM timeseries_points WHERE tenant=$1 AND endpoint=$2 AND path=$3 AND (seconds,nanos)>=($4,$5) AND (seconds,nanos)<=($6,$7) ORDER BY seconds,nanos,sequence`, tenant, endpoint, path, from.Unix(), from.Nanosecond(), to.Unix(), to.Nanosecond())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []apiv1.TimeSeriesPoint{}
	for rows.Next() {
		var seconds int64
		var nanos int
		var kind, raw string
		if err := rows.Scan(&seconds, &nanos, &kind, &raw); err != nil {
			return nil, err
		}
		typ, ok := seriesTypes[kind]
		if !ok {
			return nil, fmt.Errorf("unknown time series value type %q", kind)
		}
		value := reflect.New(typ)
		if err := json.Unmarshal([]byte(raw), value.Interface()); err != nil {
			return nil, fmt.Errorf("invalid time series value: %w", err)
		}
		points = append(points, apiv1.TimeSeriesPoint{T: time.Unix(seconds, int64(nanos)).UTC(), V: value.Elem().Interface()})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return points, nil
}

// PruneTimeSeries removes points strictly before the cutoff for the device.
func (s *TimeSeries) PruneTimeSeries(tenant, endpoint string, before time.Time) error {
	_, err := deleteInBatches(context.Background(), s.db, `DELETE FROM timeseries_points WHERE ctid = ANY(ARRAY(SELECT ctid FROM timeseries_points WHERE tenant=$1 AND endpoint=$2 AND (seconds,nanos)<($3,$4) LIMIT $5))`, tenant, endpoint, before.Unix(), before.Nanosecond())
	return err
}

package memory

import (
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m"
)

type seriesStore[P any] interface {
	Append(tenant, endpoint, path string, at time.Time, value any) error
	Query(tenant, endpoint, path string, from, to time.Time) ([]P, error)
	PruneTimeSeries(tenant, endpoint string, before time.Time) error
}

type receiptSeriesKey struct{ tenant, endpoint, path, receipt string }

// TimeSeries adds receipt-keyed appends to the in-memory history store.
// The wrapped store must be used exclusively through this wrapper; direct
// appends, pruning, or multiple wrappers cannot coordinate receipt keys.
type TimeSeries[P any] struct {
	mu       sync.Mutex
	points   seriesStore[P]
	receipts map[receiptSeriesKey]time.Time
}

func NewTimeSeries[P any](points seriesStore[P]) *TimeSeries[P] {
	return &TimeSeries[P]{points: points}
}

func (s *TimeSeries[P]) Append(tenant, endpoint, path string, at time.Time, value any) error {
	return s.points.Append(tenant, endpoint, path, at, value)
}

// AppendReceipt reports whether the receipt was already stored. Empty keys do not deduplicate.
func (s *TimeSeries[P]) AppendReceipt(tenant, endpoint, path, receipt string, at time.Time, value any) (bool, error) {
	p, err := lwm2m.ParsePath(path)
	if err != nil || (!p.IsResource() && !p.IsResourceInstance()) {
		return false, fmt.Errorf("invalid resource path")
	}
	switch v := value.(type) {
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
	case float32:
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return false, fmt.Errorf("invalid value")
		}
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false, fmt.Errorf("invalid value")
		}
	default:
		return false, fmt.Errorf("value must be numeric or boolean")
	}
	key := receiptSeriesKey{tenant, endpoint, p.String(), receipt}
	s.mu.Lock()
	defer s.mu.Unlock()
	if receipt != "" {
		if _, ok := s.receipts[key]; ok {
			return true, nil
		}
	}
	if err := s.points.Append(tenant, endpoint, key.path, at, value); err != nil {
		return false, err
	}
	if receipt != "" {
		if s.receipts == nil {
			s.receipts = make(map[receiptSeriesKey]time.Time)
		}
		s.receipts[key] = at
	}
	return false, nil
}

func (s *TimeSeries[P]) Query(tenant, endpoint, path string, from, to time.Time) ([]P, error) {
	return s.points.Query(tenant, endpoint, path, from, to)
}

func (s *TimeSeries[P]) PruneTimeSeries(tenant, endpoint string, before time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.points.PruneTimeSeries(tenant, endpoint, before); err != nil {
		return err
	}
	for key, at := range s.receipts {
		if key.tenant == tenant && key.endpoint == endpoint && at.Before(before) {
			delete(s.receipts, key)
		}
	}
	return nil
}

package obs_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/obs"
)

func TestOperationDurationHistogram(t *testing.T) {
	var c obs.Counters
	c.OperationDuration("read", "succeeded", 100*time.Millisecond)
	c.OperationDuration("read", "succeeded", 250*time.Millisecond)
	c.OperationDuration("device-name", "failed", time.Second)
	c.OperationDuration("read", "queued", time.Second)
	text := probe(obs.New(nil, nil, true, &c), http.MethodGet, "/metrics").Body.String()
	for _, line := range []string{
		"# TYPE lwm2m_operation_duration_seconds histogram",
		`lwm2m_operation_duration_seconds_bucket{kind="read",status="succeeded",le="0.05"} 0`,
		`lwm2m_operation_duration_seconds_bucket{kind="read",status="succeeded",le="0.1"} 1`,
		`lwm2m_operation_duration_seconds_bucket{kind="read",status="succeeded",le="0.25"} 2`,
		`lwm2m_operation_duration_seconds_bucket{kind="read",status="succeeded",le="+Inf"} 2`,
		`lwm2m_operation_duration_seconds_sum{kind="read",status="succeeded"} 0.35`,
		`lwm2m_operation_duration_seconds_count{kind="read",status="succeeded"} 2`,
	} {
		if !strings.Contains(text, line+"\n") {
			t.Errorf("missing %q", line)
		}
	}
	if strings.Contains(text, "device-name") || strings.Contains(text, `status="queued"`) {
		t.Error("unexpected label")
	}
}

package obs_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/internal/obs"
)

func TestReceiptFailureMetricDescribesPersistenceFailures(t *testing.T) {
	var c obs.Counters
	c.ReceiptPersistFailure()
	text := probe(obs.New(nil, nil, true, &c), http.MethodGet, "/metrics").Body.String()
	for _, want := range []string{
		"# HELP lwm2m_admission_receipt_persist_failures_total Uplink receipt persistence failures.\n",
		"lwm2m_admission_receipt_persist_failures_total 1\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing metric line %q", want)
		}
	}
}

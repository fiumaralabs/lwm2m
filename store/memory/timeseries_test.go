package memory_test

import (
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"testing"
)

func TestTimeSeriesReceipt(t *testing.T) {
	storetest.TimeSeriesReceipt(t, memory.NewTimeSeries(apiv1.NewMemoryTimeSeriesStore()))
}

func TestTimeSeries(t *testing.T) {
	storetest.TimeSeries(t, func() apiv1.TimeSeriesStore { return apiv1.NewMemoryTimeSeriesStore() })
}

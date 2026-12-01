package memory_test

import (
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"testing"
)

func TestDTLSSessions(t *testing.T) {
	storetest.DTLSSessions(t, func() store.DTLSSessionStore { return memory.NewDTLSSessions() })
}

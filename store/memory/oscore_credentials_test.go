package memory_test

import (
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"testing"
)

func TestOSCORECredentials(t *testing.T) {
	storetest.OSCORECredentials(t, &memory.OSCORECredentials{})
}

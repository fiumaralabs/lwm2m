package memory_test

import (
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"testing"
)

func TestDTLSStaleWrite(t *testing.T) {
	d := &memory.Devices{}
	storetest.DTLSStaleWrite(t, d, d.Security(), d.DTLSSessionStore())
	storetest.DTLSBoundOwner(t, d, d.Security(), d.DTLSSessionStore())
}

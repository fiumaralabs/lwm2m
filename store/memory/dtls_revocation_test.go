package memory_test

import (
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"testing"
)

func TestDTLSRevocation(t *testing.T) {
	d := &memory.Devices{}
	storetest.DTLSRevocation(t, d, d.Security(), d.DTLSSessionStore())
}

func TestDTLSStaleWrite(t *testing.T) {
	d := &memory.Devices{}
	storetest.DTLSStaleWrite(t, d, d.Security(), d.DTLSSessionStore())
}

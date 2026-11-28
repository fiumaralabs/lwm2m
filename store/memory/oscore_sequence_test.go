package memory_test

import (
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"testing"
)

func TestOSCORESequences(t *testing.T) {
	storetest.OSCORESequences(t, func(*testing.T) oscore.SequenceStore { return &memory.OSCORESequences{} })
}

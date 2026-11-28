package oscore

// SequenceStore atomically reserves a disjoint range [start, start+count).
// Implementations must durably commit the high-water mark before returning.
// The key is a fingerprint of the sender key, common IV and sender ID.
// All instances using the same key material must share one store. Restoring
// an older store backup or losing it requires fresh OSCORE key material.
type SequenceStore interface {
	ReserveSequence(key [32]byte, count uint64) (start uint64, err error)
}

// DefaultSequenceReservation is the number of values reserved per write.
const DefaultSequenceReservation uint64 = 64

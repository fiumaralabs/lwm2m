package security

import "errors"

// WeakPSK rejects obvious low-entropy keys at provisioning time. Passing this
// heuristic does not guarantee entropy; use a cryptographic random generator.
func WeakPSK(key []byte) error {
	weak := errors.New("BS-10: PSK must be at least 16 bytes and not an obvious low-entropy pattern")
	if len(key) < 16 {
		return weak
	}
	var seen [256]bool
	distinct := 0
	for _, b := range key {
		if !seen[b] {
			seen[b] = true
			distinct++
		}
	}
	if distinct < 6 {
		return weak
	}
	step := key[1] - key[0]
	sequence := true
	for i := 2; i < len(key); i++ {
		if key[i]-key[i-1] != step {
			sequence = false
			break
		}
	}
	if sequence {
		return weak
	}
	for period := 1; period <= 4; period++ {
		repeating := true
		for i := period; i < len(key); i++ {
			if key[i] != key[i%period] {
				repeating = false
				break
			}
		}
		if repeating {
			return weak
		}
	}
	return nil
}

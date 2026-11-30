//go:build !linux && !darwin

package harness

// platformMounts has no mount table on this platform, so the stall rule
// stays silent.
func platformMounts() []mount { return nil }

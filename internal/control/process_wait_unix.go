//go:build unix && !darwin

package control

// Retain the serialized polling fallback where Darwin exit events are
// unavailable. A blocking reap would permit PID reuse during signalling.
func (c *systemChild) waitExitEvent() bool { return false }

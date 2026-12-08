//go:build !linux

package admin

import "time"

var checksumClockOrigin = time.Now()

// Non-Linux hosts use Go's monotonic elapsed clock. Firmware/kernel uptime
// comparisons are validated on Linux, where the controller is deployed.
func checksumTimerNow() (time.Time, uint32) {
	now := time.Now()
	return now, 1 + uint32(now.Sub(checksumClockOrigin)/time.Second)
}

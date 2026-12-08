package admin

import (
	"time"

	"golang.org/x/sys/unix"
)

// uac_time_secs uses CLOCK_MONOTONIC(1), falling back to time(NULL).
// Wall-clock corrections must not make an ordinary rearm hit the60s limit.
func checksumTimerNow() (time.Time, uint32) {
	now := time.Now()
	var value unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &value) == nil {
		return now, uint32(value.Sec)
	}
	return now, uint32(now.Unix())
}

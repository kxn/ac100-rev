package admin

import (
	"fmt"
	"time"
)

// Native AP timers are two independent weekly endpoints, not necessarily
// on the same weekday. Day0=Sunday, day7=every day; seconds are significant.
type LEDTimerEndpoint struct {
	Day    uint8 `json:"day"`
	Hour   uint8 `json:"hour"`
	Minute uint8 `json:"minute"`
	Second uint8 `json:"second"`
}

type APLEDTimer struct {
	Enabled  bool             `json:"enabled"`
	Timezone string           `json:"timezone"`
	Close    LEDTimerEndpoint `json:"close"`
	Open     LEDTimerEndpoint `json:"open"`
}

func (p *APLEDTimer) validate() error {
	if p == nil {
		return nil
	}
	if _, err := time.LoadLocation(p.Timezone); err != nil {
		return fmt.Errorf("LED 定时时区无效")
	}
	for _, e := range []LEDTimerEndpoint{p.Close, p.Open} {
		if e.Day > 7 || e.Hour > 23 || e.Minute > 59 || e.Second > 59 {
			return fmt.Errorf("LED 定时星期或时刻无效")
		}
	}
	return nil
}

// _apmngr_tmo_caculate@52a134 uses a fixed day/week of seconds and rolls
// an exact match forward when its first argument is one. Calendar AddDate
// would differ across a DST transition, and >=0 would loop at a boundary.
func ledEndpointDelay(e LEDTimerEndpoint, now time.Time) time.Duration {
	target := int(e.Hour)*3600 + int(e.Minute)*60 + int(e.Second)
	current := now.Hour()*3600 + now.Minute()*60 + now.Second()
	period := 86400
	if e.Day != 7 {
		target += int(e.Day) * 86400
		current += int(now.Weekday()) * 86400
		period *= 7
	}
	delta := target - current
	if delta <= 0 {
		delta += period
	}
	return time.Duration(delta) * time.Second
}

// Returns the current state, next operation1/2 and delay. Ties choose
// the close timer and report the current LED as on, exactly as 530418.
func nativeLEDPlan(p APLEDTimer, now time.Time) (bool, uint8, time.Duration) {
	loc, _ := time.LoadLocation(p.Timezone)
	if loc != nil {
		now = now.In(loc)
	}
	open, close := ledEndpointDelay(p.Open, now), ledEndpointDelay(p.Close, now)
	if open < close {
		return false, 1, open
	}
	return true, 2, close
}

// Existing Go window plans remain supported. Native imports use APLEDTimer
// above so differing weekdays, equal endpoints and seconds are never lost.
func windowLEDPlan(p *ServiceSchedule, now time.Time) (bool, uint8, time.Duration) {
	current := p.active(now)
	// Window endpoints are minute based. Look across a full week and dated
	// windows until the first transition; a constant plan has no timer.
	loc, _ := time.LoadLocation(p.Timezone)
	if loc == nil {
		return current, 0, 0
	}
	now = now.In(loc)
	var next time.Time
	consider := func(at time.Time) {
		if at.After(now) && (next.IsZero() || at.Before(next)) && p.active(at) != current {
			next = at
		}
	}
	for day := 0; day <= 8; day++ {
		date := now.AddDate(0, 0, day)
		for _, w := range p.Windows {
			for _, minute := range []int{w.Start, w.End} {
				at := time.Date(date.Year(), date.Month(), date.Day(), minute/60, minute%60, 0, 0, loc)
				consider(at)
			}
		}
		consider(time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, loc))
	}
	for _, d := range p.Dates {
		for _, text := range []string{d.Start, d.End} {
			date, err := time.ParseInLocation("2006-01-02", text, loc)
			if err != nil {
				continue
			}
			for day := 0; day <= 1; day++ {
				date := date.AddDate(0, 0, day)
				consider(date)
				for _, w := range p.Windows {
					for _, minute := range []int{w.Start, w.End} {
						consider(time.Date(date.Year(), date.Month(), date.Day(), minute/60, minute%60, 0, 0, loc))
					}
				}
			}
		}
	}
	if next.IsZero() {
		return current, 0, 0
	}
	op := uint8(2)
	if !current {
		op = 1
	}
	return current, op, next.Sub(now)
}

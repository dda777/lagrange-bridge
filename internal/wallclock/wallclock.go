// Package wallclock is the time the program goes by, replaced in tests.
package wallclock

import "time"

type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

type Timer interface {
	C() <-chan time.Time
	Stop()
}

// System is the clock of the computer.
type System struct{}

type systemTimer struct{ *time.Timer }

func (System) Now() time.Time                 { return time.Now() }
func (System) NewTimer(d time.Duration) Timer { return systemTimer{time.NewTimer(d)} }
func (t systemTimer) C() <-chan time.Time     { return t.Timer.C }
func (t systemTimer) Stop()                   { t.Timer.Stop() }

// Since is the longest time that may have passed from then until now. The wall
// clock may be set back and the monotonic one may stand still while the computer
// sleeps, so the larger of the two counts.
func Since(now, then time.Time) time.Duration {
	return max(0, now.Sub(then), now.Round(0).Sub(then.Round(0)))
}

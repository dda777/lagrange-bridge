// Package clocktest has a clock for tests that moves only when it is told to.
package clocktest

import (
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

type Clock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*timer
}

type timer struct {
	c  *Clock
	at time.Time
	ch chan time.Time
}

func New() *Clock { return &Clock{now: time.UnixMilli(1_700_000_000_000)} }

// NewSystemLike has both readings of the computer's clock, the time of day and the
// monotonic one, which JumpWall moves apart.
func NewSystemLike() *Clock { return &Clock{now: time.Now()} }

// JumpWall sets the time of day only, as the user or a time server does.
func (c *Clock) JumpWall(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = JumpWall(c.now, d)
}

// JumpWall moves the time of day of t, which has a monotonic reading, and leaves
// that reading.
func JumpWall(t time.Time, d time.Duration) time.Time {
	// The layout of time.Time with a monotonic reading, which is ext.
	type parts struct {
		wall uint64
		ext  int64
		loc  *time.Location
	}
	jumped := t.Add(d)
	(*parts)(unsafe.Pointer(&jumped)).ext -= int64(d)
	return jumped
}

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *Clock) NewTimer(d time.Duration) wallclock.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &timer{c: c, at: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.timers = append(c.timers, t)
	c.fire()
	return t
}

func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.fire()
}

// Waiting is how many timers are running.
func (c *Clock) Waiting() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

func (c *Clock) fire() {
	c.timers = slices.DeleteFunc(c.timers, func(t *timer) bool {
		if t.at.After(c.now) {
			return false
		}
		t.ch <- c.now
		return true
	})
}

func (t *timer) C() <-chan time.Time { return t.ch }

func (t *timer) Stop() {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	t.c.timers = slices.DeleteFunc(t.c.timers, func(o *timer) bool { return o == t })
}

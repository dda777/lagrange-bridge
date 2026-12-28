package wallclock

import (
	"testing"
	"time"
	"unsafe"
)

// parts is the layout of time.Time: with a monotonic reading, ext is that
// reading and wall holds the time of day.
type parts struct {
	wall uint64
	ext  int64
	loc  *time.Location
}

// Neither a clock that was set back nor one that stood still in a sleep must
// make a time look short. The two clocks cannot be moved apart otherwise.
func TestSinceTakesTheLongerOfBothClocks(t *testing.T) {
	then := time.Now()
	onlyMonotonic := then
	(*parts)(unsafe.Pointer(&onlyMonotonic)).ext += int64(time.Hour)
	if got := Since(onlyMonotonic, then); got != time.Hour {
		t.Error("the wall clock was set back:", got)
	}
	onlyWall := then.Add(time.Hour)
	(*parts)(unsafe.Pointer(&onlyWall)).ext -= int64(time.Hour)
	if got := Since(onlyWall, then); got != time.Hour {
		t.Error("the computer slept:", got)
	}
}

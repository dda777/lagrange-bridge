package wallclock

import (
	"testing"
	"time"
)

func TestSinceNeverRunsBack(t *testing.T) {
	then := time.Now()
	if got := Since(then.Add(time.Minute), then); got != time.Minute {
		t.Error(got)
	}
	if got := Since(then.Round(0).Add(-time.Hour), then); got != 0 {
		t.Error("the clock was set back:", got)
	}
}

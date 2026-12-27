package engine

import (
	"context"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

// A site that executes the calls names the moment before which the outcome of a
// lost one cannot be judged. It counts for every action, not only for starts.
func TestNoActionBeforeHoldUntil(t *testing.T) {
	r := newRig(t)
	r.goalOf(10)
	r.game.on("collect_output", answer{err: gp.ErrOutcomeUnknown})
	r.tick()
	r.wantCalls("start_job", 1)
	r.game.finish("1")
	r.after(TAct)
	r.wantCalls("collect_output", 1)
	until := r.clock.now.Add(90 * time.Second)
	r.HoldUntil(until)
	r.HoldUntil(until.Add(-time.Minute)) // An earlier end does not shorten it.
	// What ends the other pauses does not end this one.
	r.control.Resume++
	readings := len(r.game.all("list_industry"))
	for r.clock.now.Add(Tick).Before(until) {
		r.after(Tick)
	}
	r.wantCalls("collect_output", 1)
	if len(r.game.all("list_industry")) == readings {
		t.Error("the readings have stopped too")
	}
	if r.NotBefore().Before(until) {
		t.Errorf("may act at %v, held until %v", r.NotBefore(), until)
	}
	r.after(Tick)
	r.wantCalls("collect_output", 2)
}

func TestHoldUntilDoesNotOutlastAClockSetBack(t *testing.T) {
	r := newRig(t)
	r.goalOf(10)
	r.once()
	r.HoldUntil(r.clock.now.Add(time.Minute))
	r.clock.now = r.clock.now.Add(-48 * time.Hour)
	r.run(DefaultUnconfirmedFor + 2*Tick)
	if len(r.game.all("start_job")) == 0 {
		t.Error("held for days")
	}
	if _, err := r.Tick(context.Background()); err != nil {
		t.Error(err)
	}
}

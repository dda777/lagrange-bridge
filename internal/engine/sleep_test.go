package engine

import (
	"testing"
	"time"
)

// The computer slept while the engine looked at the recipe.
func TestSleepDuringATickStartsNothing(t *testing.T) {
	r := newRig(t, step7(5))
	r.once()
	r.game.on("list_recipes", answer{raw: `{"recipes":[{"recipe_id":7,"max_runs":9,"runs_covered":9}]}`, then: func() {
		r.clock.now = r.clock.now.Add(8 * time.Hour)
		r.stacked = r.clock.now
	}})
	r.next(Tick)
	r.wantCalls("start_job", 0)
	if len(r.unconfirmed) != 0 {
		t.Errorf("%+v", r.unconfirmed)
	}
	plans := r.planner.calls
	r.next(Tick)
	r.wantCalls("start_job", 0)
	if r.planner.calls != plans+1 {
		t.Errorf("%d plans", r.planner.calls-plans)
	}
	r.next(Tick)
	r.wantCalls("start_job", 1)
}

func TestSleepRightBeforeAnActionStopsIt(t *testing.T) {
	for _, command := range []string{"start_job", "collect_output", "stack_all"} {
		for _, back := range []bool{false, true} {
			r := newRig(t, step7(5))
			if command == "collect_output" {
				r.tick()
				r.game.finish("1")
				r.clock.now = r.clock.now.Add(TAct)
			} else {
				r.once()
				r.clock.now = r.clock.now.Add(Tick)
			}
			if command == "stack_all" {
				r.stacked = time.Time{}
			}
			before := len(r.game.all(command))
			slept := false
			r.Control = func() Control { // It is read for the second time right before the action.
				if slept {
					d := 8 * time.Hour
					if back {
						d = -d
					}
					r.clock.now = r.clock.now.Add(d)
				}
				slept = !slept
				return r.control
			}
			r.once()
			if n := len(r.game.all(command)); n != before {
				t.Errorf("%s after a sleep (back: %v)", command, back)
			}
			if len(r.unconfirmed) != 0 {
				t.Errorf("%+v", r.unconfirmed)
			}
		}
	}
}

// The state is saved between the check of the clock and the call.
func TestSleepWhileTheStateIsSaved(t *testing.T) {
	r := newRig(t, step7(5))
	r.once()
	slept := false
	r.Config.Persist = func(s State) error {
		if len(s.Unconfirmed) > 0 && !slept {
			slept = true
			r.clock.now = r.clock.now.Add(8 * time.Hour)
		}
		return nil
	}
	r.next(Tick)
	if !slept {
		t.Fatal("nothing was saved")
	}
	r.wantCalls("start_job", 0)
	if len(r.unconfirmed) != 0 {
		t.Errorf("%+v", r.unconfirmed)
	}
}

// A plan may get too old within a tick that is not a jump of the clock.
func TestPlanThatExpiresDuringATickStartsNothing(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.module("1").online = false
	r.once()
	r.planner.err = errDown
	r.run(8 * time.Minute)
	r.game.module("1").online = true
	slow := answer{raw: `{"recipes":[{"recipe_id":7,"max_runs":9,"runs_covered":9}]}`, then: func() { r.clock.now = r.clock.now.Add(5 * time.Minute) }}
	r.game.on("list_recipes", slow)
	r.run(Tick)
	r.wantCalls("list_recipes", 1)
	r.wantCalls("start_job", 0)
}

package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

// Only module "1" is allowed and waits for input. The pilot starts work of the
// goal by hand in module "2": when the input is there, only the rest is started.
func TestJobInAModuleNotAllowedIsTakenOffThePlan(t *testing.T) {
	for name, control := range map[string]Control{
		"only":     {State: StateRunning, Goal: "goal", Only: []string{"1"}},
		"excluded": {State: StateRunning, Goal: "goal", Excluded: map[string]bool{"2": true}},
	} {
		for _, runs := range []int{10, 6} {
			t.Run(name, func(t *testing.T) {
				r := newRig(t)
				r.game.add("2")
				r.goalOf(10)
				r.control = control
				r.game.recipes["7"] = recipe{covered: 0, maxRuns: 10}
				r.run(time.Minute)
				r.asked = r.clock.now // The next plan is not due by itself.
				r.put("2", job("555", "7", "running", runs, true))()
				r.game.recipes["7"] = recipe{covered: 100, maxRuns: 10}
				r.next(Tick)
				if !r.replanDue {
					t.Error("no plan is due")
				}
				r.run(TReplan)
				if n := r.game.runs(); n != 10-runs {
					t.Errorf("%d runs started, %d of 10 were there", n, runs)
				}
				r.wantKind(ForeignJob, 0)
			})
		}
	}
}

// The start in module "1" runs late, and the module is excluded by then: its job
// is not known as ours, but its work is not to be done again.
func TestJobOfALostStartInAnExcludedModuleIsTakenOffThePlan(t *testing.T) {
	r := newRig(t, step7(10))
	r.game.add("2")
	r.Config.HoldFor = DefaultUnconfirmedFor
	r.game.on("start_job", answer{err: gp.ErrOutcomeUnknown})
	r.tick()
	r.wantCalls("start_job", 1)
	r.goalOf(10)
	r.control.Excluded = map[string]bool{"1": true}
	r.run(80 * time.Second)
	r.put("1", job("50", "7", "running", 10, true))()
	r.clock.now = r.clock.now.Add(110 * time.Second) // No readings.
	r.run(TReplan)
	r.wantCalls("start_job", 1)
}

// One reading lacks the pilot's job in the tick that plans.
func TestForeignJobThatIsBackIsTakenOffThePlan(t *testing.T) {
	r := newRig(t)
	r.game.modules = nil
	r.game.add("2")
	r.game.add("1") // The planner takes the last one.
	r.goalOf(10)
	r.game.module("1").online = false
	m := r.game.module("2")
	m.job = job("555", "7", "running", 6, true)
	r.run(time.Minute)
	r.asked = time.Time{} // A plan is due in the next reading.
	r.blank(m, 1)
	r.game.module("1").online = true
	r.run(TReplan)
	if n := r.game.runs(); n != 4 {
		t.Errorf("%d runs started, 6 of 10 were there", n)
	}
	r.wantKind(ForeignJob, 1)
}

// A job that stays is taken off once: a plan made since counts on it.
func TestForeignJobIsTakenOffThePlanOnce(t *testing.T) {
	hand := job("555", "7", "running", 5, true)
	for _, hand := range []string{hand, strings.Replace(hand, `"job_id":555,`, "", 1)} {
		r := newRig(t, on("2", 8))
		r.game.add("2")
		r.game.recipes["7"] = recipe{covered: 0, maxRuns: 10}
		r.tick()
		r.put("1", hand)()
		r.run(time.Minute)
		if open := r.openSteps(); len(open) != 1 || open[0].left != 8 {
			t.Errorf("%s: %+v", hand, open)
		}
	}
}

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

// The module with the pilot's job is not in the reading that plans.
func TestForeignJobInAModuleThatIsBackIsTakenOffThePlan(t *testing.T) {
	for name, c := range map[string]struct {
		only    []string
		foreign int
	}{
		"all allowed": {nil, 1},
		"only":        {[]string{"1"}, 0},
	} {
		for _, runs := range []int{10, 6} {
			t.Run(name, func(t *testing.T) {
				r := newRig(t)
				r.game.add("2")
				r.goalOf(10)
				r.control.Only = c.only
				r.game.recipes["7"] = recipe{covered: 0, maxRuns: 10}
				all := r.game.modules
				all[1].job = job("555", "7", "running", runs, true)
				r.run(time.Minute)
				r.asked = time.Time{} // A plan is due in the next reading.
				r.game.modules = all[:1]
				r.next(Tick)
				r.game.modules = all
				r.game.recipes["7"] = recipe{covered: 100, maxRuns: 10}
				r.run(TReplan)
				if n := r.game.runs(); n != 10-runs {
					t.Errorf("%d runs started, %d of 10 were there", n, runs)
				}
				r.wantKind(ForeignJob, c.foreign)
			})
		}
	}
}

// The plan in use was made with the job in sight: it stays as it is, however often
// the module comes and goes.
func TestForeignJobThePlanCountsOnIsNotTakenOff(t *testing.T) {
	for name, hide := range map[string]func(r *rig, all []*facility){
		"no module": func(r *rig, all []*facility) { r.game.modules = all[1:] },
		"no job":    func(r *rig, all []*facility) { all[0].job = "" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, on("2", 8))
			r.game.add("2")
			r.game.recipes["7"] = recipe{covered: 0, maxRuns: 10}
			all, hand := r.game.modules, job("555", "7", "running", 5, true)
			all[0].job = hand
			r.tick()
			for range 3 {
				hide(r, all)
				r.next(Tick)
				r.game.modules, all[0].job = all, hand
				r.next(Tick)
				if open := r.openSteps(); len(open) != 1 || open[0].left != 8 {
					t.Errorf("%+v", open)
				}
			}
		})
	}
}

// The game names the pilot's job when it refuses a start, and the next reading
// lacks it.
func TestForeignJobFromABusyReplyIsTakenOffThePlan(t *testing.T) {
	hand := job("555", "7", "running", 10, true)
	r := newRig(t, step7(5), on("2", 5))
	r.game.add("2")
	r.game.on("start_job", answer{raw: gameError("busy", `,"job":`+hand)})
	r.tick()
	r.wantCalls("start_job", 1)
	r.planner.plan.Steps = nil
	r.next(TAct)
	r.put("1", hand)()
	r.run(TReplan)
	r.wantCalls("start_job", 1)
	r.wantKind(ForeignJob, 1)
}

// The pilot does the whole goal by hand while the engine does not look. Whether the
// first reading since shows his job, lists its module without it, or lacks the
// module, none of it is done again.
func TestWorkDoneByHandWhileNobodyLookedIsNotRepeated(t *testing.T) {
	sleep := func(r *rig) { r.clock.now = r.clock.now.Add(time.Hour) }
	for name, away := range map[string]func(r *rig){
		"restart": func(r *rig) { r.restart(); sleep(r) },
		"sleep":   sleep,
		"outage":  func(r *rig) { r.outage(4 * time.Minute) },
		"idle": func(r *rig) {
			r.control.State = StateIdle
			r.next(Tick)
			sleep(r)
			r.control.State = StateRunning
		},
		"excluded": func(r *rig) {
			r.control.Excluded = map[string]bool{"2": true}
			r.run(TReplan)
			r.control.Excluded = nil
		},
		"another ship": func(r *rig) {
			all := r.game.modules
			r.game.modules = []*facility{{id: "91", name: "Printer", online: true}}
			r.run(TReplan)
			r.game.modules = all
		},
	} {
		for _, first := range []string{"shown", "no job", "no module"} {
			t.Run(name+", "+first, func(t *testing.T) {
				r := newRig(t)
				r.game.add("2")
				r.goalOf(10)
				r.game.recipes["7"] = recipe{covered: 0, maxRuns: 10}
				r.run(time.Minute)
				away(r)
				all, hand := r.game.modules, job("555", "7", "running", 10, true)
				switch first {
				case "shown":
					all[1].job = hand
				case "no module":
					r.game.modules = all[:1]
				}
				r.next(TCalmMax)
				r.game.modules, all[1].job = all, hand
				r.game.recipes["7"] = recipe{covered: 100, maxRuns: 10}
				r.run(TReplan)
				if n := r.game.runs(); n != 0 {
					t.Errorf("%d runs started", n)
				}
				r.wantKind(ForeignJob, 1)
			})
		}
	}
}

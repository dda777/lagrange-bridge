package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// spread plans what is left of the goal evenly over the free modules, as the
// site does.
func (r *rig) spread(goal int) {
	r.planner.ask = func(industry json.RawMessage) (p Plan) {
		runs, free := jobsIn(industry)
		for _, d := range r.kinds(Collected) {
			runs += d.Runs
		}
		left := goal - runs
		for i, id := range free {
			if n := left / (len(free) - i); n > 0 {
				left -= n
				p.Steps = append(p.Steps, Step{ModuleID: id, RecipeID: "7", Runs: n})
			}
		}
		return p
	}
}

func (r *rig) setLeft(id, left string) {
	m := r.game.module(id)
	m.job = strings.Replace(m.job, `"seconds_left":60.0`, `"seconds_left":`+left, 1)
}

// twoOf10 has 10 of 10 runs in modules "1" and "2", and a free module "3".
func twoOf10(t *testing.T) *rig {
	r := newRig(t)
	r.game.add("2")
	r.spread(10)
	r.tick()
	r.setLeft("1", "3600.0")
	r.after(TAct)
	r.wantCalls("start_job", 2)
	r.setLeft("2", "3600.0")
	r.run(time.Minute)
	r.game.add("3")
	return r
}

func TestReadingsWithoutOurJob(t *testing.T) {
	for _, state := range []string{"running", "paused"} {
		for n := 1; n <= 4; n++ {
			r := twoOf10(t)
			m := r.game.module("2")
			if state == "paused" {
				m.job = strings.NewReplacer(`"running"`, `"paused"`, `"seconds_left":3600.0,`, "").Replace(m.job)
				r.after(Tick)
			}
			real := m.job
			r.asked = r.clock.now.Add(-time.Hour) // A plan is due, and asked for in the next tick.
			m.job = ""
			for i := range n {
				r.next(Tick)
				if i < 2 {
					if runs, free := jobsIn(r.planner.industry); runs != 10 || len(free) != 1 {
						t.Fatalf("%s, reading %d: the planner sees %d runs and %v free", state, i+1, runs, free)
					}
					if s := r.Snapshot(); s.Jobs["2"].JobID == "" {
						t.Fatalf("%s, reading %d: the job is forgotten", state, i+1)
					}
				}
			}
			if n < 3 {
				m.job = real
			}
			r.run(3 * time.Minute)
			if runs := r.game.runs(); n < 3 && runs != 10 || n >= 3 && runs != 15 {
				t.Errorf("%s: %d readings without the job: %d runs started, the goal is 10", state, n, runs)
			}
			r.wantKind(ForeignJob, 0)
			r.wantKind(Collected, 0)
		}
	}
}

// The job counts as cancelled, a plan has its work, and then it is there again.
func TestCancelledJobThatIsBackIsTakenOffThePlan(t *testing.T) {
	r := twoOf10(t)
	r.game.module("3").online = false
	m := r.game.module("2")
	real := m.job
	m.job = ""
	m.online = false
	for range 3 + 6 {
		r.next(Tick)
	}
	r.planner.plan = Plan{Steps: []Step{{ModuleID: "3", RecipeID: "7", Runs: 5}}}
	r.planner.ask = nil
	r.asked = time.Time{}
	r.next(Tick)
	if len(r.openSteps()) != 1 {
		t.Fatalf("%+v", r.openSteps())
	}
	m.job = real
	r.game.module("3").online = true
	r.planner.err = errDown
	r.next(Tick)
	if len(r.openSteps()) != 0 || r.Snapshot().Jobs["2"].JobID == "" {
		t.Errorf("%+v", r.openSteps())
	}
	r.run(TAct + Tick)
	r.wantCalls("start_job", 2)
}

func TestReadingsWithoutOurJobAfterARestart(t *testing.T) {
	r := twoOf10(t)
	m := r.game.module("2")
	real := m.job
	m.job = ""
	r.next(Tick)
	r.restart()
	r.next(Tick)
	r.next(Tick)
	if runs, _ := jobsIn(r.planner.industry); runs != 10 {
		t.Errorf("the planner sees %d runs", runs)
	}
	m.job = real
	r.run(2 * time.Minute)
	r.wantCalls("start_job", 2)

	m.job = ""
	r.restart()
	r.run(2 * time.Minute)
	if r.game.runs() != 15 {
		t.Errorf("%d runs, the cancelled ones are not done again", r.game.runs())
	}
}

// Readings with the job, or without the module, do not add up to a cancelled job.
func TestOnlyReadingsInARowCancelAJob(t *testing.T) {
	r := twoOf10(t)
	m := r.game.module("2")
	real := m.job
	for range 5 {
		m.job = ""
		r.next(Tick)
		r.next(Tick)
		m.job = real
		r.next(Tick)
	}
	r.run(2 * time.Minute)
	r.wantCalls("start_job", 2)
}

// A finished job that is gone was collected, but only GoneAfter readings show that it
// is gone.
func TestFinishedJobIsGoneAfterThreeReadings(t *testing.T) {
	for _, how := range []string{"ready", "due"} {
		r := newRig(t, step7(5))
		r.tick()
		r.control.State = StatePaused
		r.after(Tick)
		if how == "ready" {
			r.game.finish("1")
			r.after(Tick)
		} else {
			r.clock.now = r.clock.now.Add(time.Minute)
		}
		r.game.module("1").job = ""
		for range DefaultGoneAfter - 1 {
			r.next(Tick)
			r.wantKind(Collected, 0)
			if len(r.Snapshot().Jobs) != 1 {
				t.Fatalf("%s: forgotten too early", how)
			}
		}
		r.next(Tick)
		r.wantKind(Collected, 1)
		if len(r.Snapshot().Jobs) != 0 {
			t.Errorf("%s: %+v", how, r.Snapshot().Jobs)
		}
	}
}

// Its finish time passes while the readings lack it.
func TestJobThatFinishesOutOfTheReadingsIsKept(t *testing.T) {
	r := twoOf10(t)
	r.setLeft("2", "3600.0")
	m := r.game.module("2")
	m.job = strings.Replace(m.job, `"seconds_left":3600.0`, `"seconds_left":10.0`, 1)
	r.next(Tick)
	real := m.job
	m.job = ""
	r.next(Tick)
	r.next(Tick) // Over by now.
	if r.Snapshot().Jobs["2"].JobID == "" {
		t.Error("forgotten")
	}
	m.job = real
	r.run(time.Minute)
	r.wantKind(Collected, 0)
}

// An absent job of ours does not free its module: no start, and no complaint
// about a free module.
func TestModuleWithAnAbsentJobIsNotFree(t *testing.T) {
	r := newRig(t, step7(5), step7(5))
	r.tick()
	r.setLeft("1", "3600.0")
	r.run(time.Minute)
	r.Config.GoneAfter = 100
	r.game.module("1").job = ""
	r.run(5 * time.Minute)
	r.wantCalls("start_job", 1)
	r.wantKind(Stuck, 0)
	if r.after(Tick) {
		t.Error("done")
	}
}

func TestExcludedModuleWithAnAbsentJobIsNotOffered(t *testing.T) {
	r := twoOf10(t)
	r.control.Excluded = map[string]bool{"2": true}
	r.game.module("2").job = ""
	r.after(time.Minute)
	if runs, free := jobsIn(r.planner.industry); runs != 10 || strings.Join(free, "") != "3" || strings.Count(string(r.planner.industry), `"name":""`) != 1 {
		t.Errorf("%s", r.planner.industry)
	}
}

// Another ready job in the module is not ours, whatever we started there.
func TestAnotherReadyJobIsNotCollected(t *testing.T) {
	r := newRig(t, step7(5))
	r.Config.ActionsPerTick = 1
	r.tick()
	r.game.finish("1")
	r.clock.now = r.clock.now.Add(Tick) // Too soon for the next action.
	r.once()
	r.game.module("1").job = job("777", "7", "ready", 5, true)
	r.run(5 * time.Minute)
	r.wantCalls("collect_output", 0)
	if d := r.wantKind(ForeignJob, 1)[0]; d.ModuleID != "1" {
		t.Errorf("%+v", d)
	}
}

// The time a job takes is only an estimate until it was read: that it is over
// says nothing about a job that no reading has shown.
func TestJobNotReadYetIsNotFinished(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("list_recipes", answer{raw: `{"recipes":[{"recipe_id":7,"max_runs":9,"runs_covered":9,"run_seconds":1.0}]}`})
	r.tick()
	r.game.module("1").job = ""
	r.restart()
	r.next(2 * time.Minute)
	if len(r.Snapshot().Jobs) != 1 {
		t.Error("forgotten")
	}
}

func TestJobThatIsBackRequestsAPlan(t *testing.T) {
	r := twoOf10(t)
	r.game.module("3").online = false
	m := r.game.module("2")
	real := m.job
	m.job, m.online = "", false
	r.run(3 * Tick)
	m.job = real
	r.asked, r.replanDue = r.clock.now, false
	r.next(Tick)
	if !r.replanDue {
		t.Error("no plan is due")
	}
}

// Readings before and after a gap do not add up.
func TestGapBetweenReadingsWithoutOurJob(t *testing.T) {
	for _, gap := range []time.Duration{30 * time.Minute, -30 * time.Minute} {
		r := twoOf10(t)
		r.game.module("2").job = ""
		r.next(Tick)
		r.next(Tick)
		r.next(gap)
		if r.Snapshot().Jobs["2"].JobID == "" {
			t.Errorf("forgotten at the first reading after %v", gap)
		}
	}
}

// After a restart nothing but the saved job tells that there was one.
func TestCancelledJobRequestsAPlanAfterARestart(t *testing.T) {
	r := twoOf10(t)
	m := r.game.module("2")
	m.job = strings.Replace(m.job, `"runs":`, `"makes":[{"type_id":88,"quantity":5.0}],"runs":`, 1)
	r.after(time.Minute) // A change of the finish time, so that it is saved.
	m.job = ""
	r.restart()
	for range 3 {
		if r.replanDue {
			t.Error("too early")
		}
		r.next(Tick)
		if len(r.Snapshot().Jobs) == 2 {
			r.asked, r.replanDue = r.clock.now, false
		}
	}
	if !r.replanDue {
		t.Error("no plan is due")
	}
}

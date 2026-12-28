package engine

import (
	"strings"
	"testing"
	"time"
)

// heldText returns the decisions about a recipe that is not started for now.
func (r *rig) heldText() (got []Decision) {
	for _, d := range r.kinds(Stuck) {
		if strings.Contains(d.Text, "not started again") {
			got = append(got, d)
		}
	}
	return got
}

func TestHoldOutOfSightIsReported(t *testing.T) {
	r, _ := lostLongStart(t, 6, "")
	r.run(time.Hour)
	d := r.heldText()
	if len(d) < 5 || len(d) > 6 {
		t.Fatalf("told %d times in an hour: %+v", len(d), r.feed)
	}
	end := stamp(r.Snapshot().MissingSince["1"].Add(DefaultOutOfSightFor + 6*time.Hour))
	if d[0].ModuleID != "1" || d[0].Recipe != "R7" || d[0].Runs != 5 || !strings.Contains(d[0].Text, end) || !strings.Contains(d[0].Text, "module 1") {
		t.Errorf("%+v, want %s", d[0], end)
	}
	for i := range d[1:] {
		if d[i+1].At.Sub(d[i].At) < TAlert {
			t.Errorf("%v after %v", d[i+1].At, d[i].At)
		}
	}
}

// The module of the lost start is there, and the call may still run elsewhere.
func TestHoldInSightIsReported(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.Config.HoldFor = 25 * time.Minute
	r.game.on("start_job", lost(nil))
	r.tick()
	end := stamp(r.unconfirmed["1"][0].At.Add(25 * time.Minute))
	r.planner.plan.Steps = []Step{on("2", 5)}
	r.run(24 * time.Minute)
	r.wantCalls("start_job", 1)
	d := r.heldText()
	if len(d) != 3 {
		t.Fatalf("told %d times: %+v", len(d), r.feed)
	}
	if d[0].ModuleID != "2" || d[0].Recipe != "Lens" && d[0].Recipe != "R7" && d[0].Recipe != "7" || !strings.Contains(d[0].Text, end) {
		t.Errorf("%+v, want %s", d[0], end)
	}
	r.run(3 * time.Minute)
	r.wantCalls("start_job", 2)
}

func TestHoldWithoutWorkForItIsNotReported(t *testing.T) {
	r := newRig(t, step7(5))
	r.Config.HoldFor = 25 * time.Minute
	r.game.on("start_job", lost(nil))
	r.tick()
	r.planner.plan.Steps = nil
	r.run(20 * time.Minute)
	if d := r.heldText(); len(d) != 0 {
		t.Errorf("%+v", d)
	}
}

// Without the outputs of the recipe the planner cannot count on a job out of
// sight: the engine holds the recipe itself.
func TestJobWithUnknownOutputHoldsItsRecipe(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.game.recipes["8"] = recipe{covered: 9, maxRuns: 9}
	r.tick()
	r.game.modules = r.game.modules[1:]
	// The planner does not see the output, and plans the work again.
	r.planner.plan.Steps = []Step{on("2", 5), {ModuleID: "2", RecipeID: "8", Runs: 1}}
	r.run(20 * time.Minute)
	starts := r.wantCalls("start_job", 2)
	if string(starts[1].args["recipe_id"]) != "8" {
		t.Fatalf("the work is done twice: %v", starts)
	}
	if d := r.kinds(Stuck)[0]; !strings.Contains(d.Text, "output is not known") || !strings.Contains(d.Text, "not started again") {
		t.Errorf("%+v", d)
	}
	r.game.module("2").job = ""
	r.game.recipes["8"] = recipe{covered: 0, maxRuns: 9}
	r.run(20 * time.Minute)
	n := 0
	for _, c := range r.game.all("start_job")[2:] {
		if string(c.args["recipe_id"]) == "7" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d starts after the window", n)
	}
}

func TestJobWithKnownOutputDoesNotHoldItsRecipe(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.game.on("list_recipes", answer{raw: `{"recipes":[{"recipe_id":7,"name":"R7","max_runs":9,"runs_covered":9,"run_seconds":240.0,"outputs_per_run":[{"name":"Plate","type_id":88,"per_run":2.0}]}]}`})
	r.tick()
	r.game.modules = r.game.modules[1:]
	r.planner.plan.Steps = []Step{on("2", 1)} // More work than that job does.
	r.run(TReplan + 5*Tick)
	r.wantCalls("start_job", 2)
}

// The job was not read yet, and one reading shows its module free.
func TestJobWithUnknownOutputHoldsItsRecipeWhenAbsent(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.Config.GoneAfter = 20
	r.tick()
	real := r.game.module("1").job
	r.game.module("1").job = ""
	r.planner.plan.Steps = []Step{on("2", 5)}
	r.run(replanSoon + 5*Tick)
	r.after(TReplan)
	r.run(5 * Tick)
	r.wantCalls("start_job", 1)
	r.game.module("1").job = real
	r.run(Tick)
	if len(r.heldText()) != 1 {
		t.Errorf("%+v", r.feed)
	}
}

// The plan was made while the output of a job was not known, so it has the work of
// that job. Then the job is there again, or its output is in the cargo.
func TestPlanThatDidNotCountOnAJobIsCorrected(t *testing.T) {
	for _, how := range []string{"missing", "absent"} {
		for _, then := range []string{"running", "collected"} {
			t.Run(how+" then "+then, func(t *testing.T) {
				r := newRig(t, step7(5))
				r.game.add("2")
				r.tick()
				all, real := r.game.modules, r.game.module("1").job
				if how == "missing" {
					r.game.modules = all[1:]
				} else {
					r.game.module("1").job = ""
				}
				r.planner.plan.Steps = []Step{on("2", 5)}
				r.asked = time.Time{}
				r.next(Tick)
				if len(r.openSteps()) != 1 {
					t.Fatalf("%+v", r.openSteps())
				}
				r.game.modules = all
				if then == "running" {
					r.game.module("1").job = real
				} else {
					r.game.module("1").job = ""
					r.Config.GoneAfter = 1
				}
				r.planner.err = errDown
				r.run(2 * time.Minute)
				r.wantCalls("start_job", 1)
				if len(r.openSteps()) != 0 {
					t.Errorf("%+v", r.openSteps())
				}
			})
		}
	}
}

func TestCorrectedPlanIsFollowedByANewOne(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.tick()
	all := r.game.modules
	r.game.modules = all[1:]
	r.planner.plan.Steps = []Step{on("2", 5)}
	r.asked = time.Time{}
	r.next(Tick)
	r.game.modules = all
	r.asked, r.replanDue = r.clock.now, false
	r.next(Tick)
	if !r.replanDue {
		t.Error("no plan is due")
	}
}

// A job that was given up is in the next plan by right.
func TestPlanAfterAGivenUpJobIsNotCorrected(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.tick()
	r.game.modules = r.game.modules[1:]
	r.run(20 * time.Minute)
	if len(r.uncounted) != 1 {
		t.Fatalf("%+v", r.uncounted)
	}
	r.run(20 * time.Minute)
	if len(r.givenUp()) != 1 || len(r.uncounted) != 0 {
		t.Errorf("%+v", r.uncounted)
	}
}

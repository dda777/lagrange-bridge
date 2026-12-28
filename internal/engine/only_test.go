package engine

import (
	"strings"
	"testing"
	"time"
)

func TestOnly(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.control.Only = []string{"2"}
	r.run(time.Hour)
	r.wantCalls("start_job", 0) // Only module 1 has work.
	r.wantCalls("list_recipes", 0)
	if _, free := jobsIn(r.planner.industry); strings.Join(free, "") != "2" {
		t.Errorf("%s", r.planner.industry)
	}
	r.planner.plan.Steps = []Step{on("1", 5), on("2", 5)}
	r.run(TReplan + Tick)
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["module_id"]) != "2" {
		t.Error(c)
	}

	// The job stays when its module is taken off the list.
	r.game.finish("2")
	r.control.Only = []string{"1"}
	plans := r.planner.calls
	r.run(time.Minute)
	r.wantCalls("collect_output", 0)
	if c := r.wantCalls("start_job", 2)[1]; string(c.args["module_id"]) != "1" {
		t.Error(c)
	}
	if r.planner.calls == plans {
		t.Error("no plan after the list was changed")
	}
	if d := r.kinds(Stuck); len(d) == 1 && (d[0].Reason != ReasonExcluded || d[0].RecipeID != "7") {
		t.Errorf("%+v", d)
	}
	if len(r.kinds(Stuck)) != 1 || !strings.Contains(string(r.planner.industry), `"module_id":2,"name":""`) {
		t.Errorf("%+v %s", r.kinds(Stuck), r.planner.industry)
	}
	r.control.Only = nil
	r.run(time.Minute)
	r.wantCalls("collect_output", 1)
}

func TestExcludedAppliesOnTopOfOnly(t *testing.T) {
	r := newRig(t, step7(5), on("2", 5))
	r.game.add("2")
	r.control.Only = []string{"1", "2"}
	r.control.Excluded = map[string]bool{"1": true}
	r.run(time.Minute)
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["module_id"]) != "2" {
		t.Error(c)
	}
}

func TestOnlyIsReadBeforeEveryAction(t *testing.T) {
	r := newRig(t, step7(5))
	r.once()
	r.game.on("list_recipes", answer{raw: `{"recipes":[{"recipe_id":7,"max_runs":9,"runs_covered":9}]}`, then: func() { r.control.Only = []string{"2"} }})
	r.next(Tick)
	r.wantCalls("list_recipes", 1)
	r.wantCalls("start_job", 0)
}

// Merged stacks have other ids, and the pilot may be at work with them.
func TestNoStackingWhileOnlySomeModulesAreAllowed(t *testing.T) {
	r := newRig(t)
	r.control.Only = []string{"1"}
	r.stacked = time.Time{}
	r.run(time.Hour)
	r.wantCalls("stack_all", 0)
	r.control.Only = nil
	r.run(Tick)
	r.wantCalls("stack_all", 1)
	r.control.Only = []string{"1"}
	r.run(Tick)
	r.control.Only = nil
	r.run(TStack - 3*Tick)
	r.wantCalls("stack_all", 1)
	r.run(3 * Tick)
	r.wantCalls("stack_all", 2)

	// The list was made between the reading and the action.
	r = newRig(t)
	r.once()
	r.clock.now = r.clock.now.Add(Tick)
	r.stacked = time.Time{}
	n := 0
	r.Control = func() Control {
		if n++; n > 1 {
			r.control.Only = []string{"1"}
		}
		return r.control
	}
	r.once()
	r.wantCalls("stack_all", 0)
}

// While its module was not allowed, the pilot may have started a job by hand.
func TestOnlyShortensTheWindowOfALostStart(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(r.put("1", job("50", "7", "running", 5, true))))
	r.tick()
	r.control.Only = []string{"2"}
	r.outage(4 * time.Minute)
	r.control.Only = nil
	r.outage(4 * time.Minute)
	r.run(3 * TCalmMax)
	r.wantKind(Started, 0)
	r.wantKind(ForeignJob, 1)
}

func TestChangeOfOnlyRequestsAPlan(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.game.recipes["7"] = recipe{covered: 0, maxRuns: 5}
	r.tick()
	for _, only := range [][]string{{"2"}, {"1"}, nil} {
		r.asked, r.replanDue = r.clock.now, false
		r.control.Only = only
		r.next(Tick)
		if !r.replanDue {
			t.Errorf("no plan is due with %v", only)
		}
	}
}

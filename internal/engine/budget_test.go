package engine

import (
	"testing"
	"time"
)

func TestPlanThatNeverShrinksIsBounded(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.produce(5 * time.Hour)
	if n := r.game.runs(); n != 9 { // ceil(5 * 1.5) + 1
		t.Errorf("%d runs for a goal of 5", n)
	}
	if d := r.wantKind(BudgetSpent, 1)[0]; d.Recipe != "R7" || d.Runs != 9 {
		t.Errorf("%+v", d)
	}
	r.wantKind(WaitingInput, 0)
	r.wantCalls("collect_output", len(r.game.all("start_job")))
	r.restart()
	r.produce(time.Hour)
	if n := r.game.runs(); n != 9 {
		t.Errorf("%d runs after a restart", n)
	}
	r.control.Resume++
	r.produce(time.Hour)
	if n := r.game.runs(); n != 18 {
		t.Errorf("%d runs after a reset", n)
	}
	r.control.Goal = "new"
	r.produce(time.Hour)
	if n := r.game.runs(); n != 27 {
		t.Errorf("%d runs after a new goal", n)
	}
}

func TestBudgetIsNotRaisedByLaterPlans(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.recipes["8"] = recipe{covered: 100, maxRuns: 50}
	r.tick()
	r.planner.plan.Steps = []Step{step7(500), recipe8(2)}
	r.produce(time.Hour)
	if s := r.Snapshot(); s.Budget["7"] != 9 || s.Budget["8"] != 4 || s.StartedRuns["7"] != 9 || s.StartedRuns["8"] != 4 {
		t.Errorf("%+v", s)
	}
}

func TestBudgetCountsConfirmedStarts(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(r.put("1", job("50", "7", "running", 5, true))))
	r.tick()
	r.after(TCalm)
	if s := r.Snapshot(); s.StartedRuns["7"] != 5 {
		t.Errorf("%+v", s)
	}
}

func TestBudgetAddsUpTheModules(t *testing.T) {
	r := newRig(t, step7(5), on("2", 5))
	r.game.add("2")
	r.Config.BudgetFactor, r.Config.BudgetSlack = 2, 3
	r.tick()
	if s := r.Snapshot(); s.Budget["7"] != 23 {
		t.Errorf("%+v", s)
	}
}

// An incomplete plan still starts jobs, so it is bounded too; the first
// complete one sets the final budget.
func TestBudgetOfAnIncompletePlan(t *testing.T) {
	r := newRig(t, step7(5))
	r.planner.plan.Missing = []string{"Water"}
	r.tick()
	r.produce(time.Hour)
	if n := r.game.runs(); n != 9 {
		t.Errorf("%d runs", n)
	}
	r.planner.plan.Missing = nil
	r.planner.plan.Steps = []Step{step7(20)}
	r.produce(TReplan + Tick)
	if s := r.Snapshot(); s.Budget["7"] != 9+31 {
		t.Errorf("%+v", s)
	}
}

func TestSpentBudgetDoesNotHoldOtherRecipes(t *testing.T) {
	r := newRig(t, step7(5), recipe8(1))
	r.game.recipes["7"] = recipe{covered: 100, maxRuns: 50}
	r.game.recipes["8"] = recipe{covered: 100, maxRuns: 50}
	r.tick()
	r.produce(time.Hour)
	if s := r.Snapshot(); s.StartedRuns["8"] != 3 {
		t.Errorf("%+v", s)
	}
}

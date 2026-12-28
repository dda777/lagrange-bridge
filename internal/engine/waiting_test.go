package engine

import (
	"strings"
	"testing"
	"time"
)

// waiting returns the decisions that ask for the pilot, by reason.
func (r *rig) waiting(reason string) (got []Decision) {
	for _, d := range r.kinds(WaitingPilot) {
		if d.Reason == reason {
			got = append(got, d)
		}
	}
	return got
}

func (r *rig) wantWaiting(reason string, n int) []Decision {
	r.t.Helper()
	got := r.waiting(reason)
	if len(got) != n || len(r.kinds(WaitingPilot)) != n {
		r.t.Fatalf("%d decisions for %s, want %d: %+v", len(got), reason, n, r.kinds(WaitingPilot))
	}
	return got
}

func TestSpentBudgetWaitsForThePilot(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.produce(time.Hour)
	if d := r.wantWaiting(ReasonBudget, 1)[0]; d.Recipe != "R7" || d.Runs != 9 {
		t.Errorf("%+v", d)
	}
	if d := r.wantKind(BudgetSpent, 1)[0]; !d.At.Equal(r.waiting(ReasonBudget)[0].At) {
		t.Errorf("told later than %v", d.At)
	}

	// A restarted caller learns it at once, even with no plan.
	r.restart()
	err := r.planner.err
	r.planner.err = errDown
	r.next(Tick)
	if d := r.wantWaiting(ReasonBudget, 2)[1]; d.Recipe != "R7" {
		t.Errorf("%+v", d)
	}
	r.planner.err = err
	r.produce(time.Hour)
	r.wantWaiting(ReasonBudget, 2)

	// While the resume waits for a plan with the recipe, the pilot is not needed.
	steps := r.planner.plan.Steps
	r.planner.plan.Steps, r.planner.plan.Incomplete = nil, true
	r.control.Resume++
	r.produce(time.Hour)
	r.restart()
	r.produce(time.Hour)
	r.wantWaiting(ReasonBudget, 2)
	r.planner.plan.Steps = steps
	r.produce(time.Hour)
	r.wantWaiting(ReasonBudget, 3) // One more plan's worth, and it is spent again.
	r.planner.plan.Incomplete = false

	r.control.Goal = "new"
	r.planner.plan.Steps = nil
	r.restart()
	r.produce(time.Hour)
	r.wantWaiting(ReasonBudget, 3)
}

func TestResumeWhileTheBridgeIsOffEndsABudgetStop(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.produce(time.Hour)
	r.restart()
	r.control.Resume++
	r.produce(time.Hour)
	if n := r.game.runs(); n != 18 {
		t.Errorf("%d runs", n)
	}
}

func TestPausedEngineDoesNotWaitForAResume(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.produce(time.Hour)
	r.restart()
	r.control.State = StatePaused
	r.run(time.Minute)
	r.wantWaiting(ReasonBudget, 1)
	r.control.State = StateRunning
	r.run(Tick)
	r.wantWaiting(ReasonBudget, 2)
}

func TestLostActionsDoNotWaitForThePilot(t *testing.T) {
	r := newRig(t, step7(5))
	for range 100 {
		r.game.on("start_job", lost(nil))
	}
	r.tick()
	r.run(time.Hour)
	if len(r.kinds(Errors)) == 0 {
		t.Fatal("no stop")
	}
	r.wantKind(WaitingPilot, 0)
}

func TestResumeAfterLostActionsLeavesTheBudget(t *testing.T) {
	r := newRig(t, step7(5))
	for range 3 {
		r.game.on("start_job", lost(nil))
	}
	r.tick()
	r.run(5 * time.Minute)
	r.wantCalls("start_job", 3)
	want := r.Snapshot().Budget["7"]
	r.planner.plan.Steps = []Step{step7(50)}
	r.control.Resume++
	r.produce(2 * time.Hour)
	if s := r.Snapshot(); want != 9 || s.Budget["7"] != want || s.StartedRuns["7"] != want {
		t.Errorf("%+v", s)
	}
}

func TestResumeIsForTheSpentRecipesOnly(t *testing.T) {
	r := newRig(t, step7(5), recipe8(10))
	r.game.recipes["8"] = recipe{covered: 0, maxRuns: 50}
	r.tick()
	r.produce(time.Hour)
	if s := r.Snapshot(); s.Budget["7"] != 9 || s.Budget["8"] != 16 || s.StartedRuns["8"] != 0 {
		t.Fatalf("%+v", s)
	}
	r.planner.plan.Steps = []Step{step7(5), recipe8(100)}
	r.control.Resume++
	r.produce(TReplan)
	if s := r.Snapshot(); s.Budget["7"] != 18 || s.Budget["8"] != 16 || s.Rearm {
		t.Errorf("%+v", s)
	}
}

func TestAnotherShipWaitsForThePilot(t *testing.T) {
	r, _, old := boarded(t)
	r.run(30 * time.Minute)
	if d := r.wantWaiting(ReasonAway, 1)[0]; d.Text == "" {
		t.Errorf("%+v", d)
	}
	if n := len(r.otherShip()); n != 3 {
		t.Errorf("told %d times", n)
	}
	r.restart()
	r.run(30 * time.Minute)
	r.wantWaiting(ReasonAway, 2)
	// Home and away again: another stop.
	next := r.game.modules
	r.game.modules = old
	r.run(time.Minute)
	r.game.modules = next
	r.run(time.Minute)
	r.wantWaiting(ReasonAway, 3)
	// A resume meant for one ship is used up by the next one.
	r.control.Resume++
	r.game.modules = []*facility{{id: "21", name: "Printer", online: true}}
	r.run(time.Minute)
	r.wantWaiting(ReasonAway, 4)
	r.control.Resume++
	r.run(time.Hour)
	if len(r.waiting(ReasonAway)) != 4 {
		t.Errorf("%+v", r.kinds(WaitingPilot))
	}
}

// No resume helps while nothing is listed.
func TestNoModulesDoNotWaitForThePilot(t *testing.T) {
	r, _, _ := boarded(t)
	next := r.game.modules
	r.game.modules = nil
	r.run(time.Hour)
	r.wantKind(WaitingPilot, 0)
	r.game.modules = next
	r.run(Tick)
	r.wantWaiting(ReasonAway, 1)
}

func TestForeignJobTextSaysNoMoreThanItKnows(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.module("1").job = job("50", "7", "running", 5, true)
	r.tick()
	if d := r.wantKind(ForeignJob, 1)[0]; !strings.Contains(d.Text, "not started by this engine") {
		t.Errorf("%+v", d)
	}
	r = newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	r.game.on("collect_output", answer{raw: gameError("not_yours", "")})
	r.after(TAct)
	if d := r.wantKind(ForeignJob, 1)[0]; !strings.Contains(d.Text, "not started by this engine") {
		t.Errorf("%+v", d)
	}
}

// The queue lacks material for something else all the time, so no plan is complete.
func TestProvisionalBudgetWaitsForThePilot(t *testing.T) {
	r := newRig(t, step7(5))
	r.planner.plan.Incomplete, r.planner.plan.Missing = true, []string{"Water"}
	r.tick()
	r.produce(5 * time.Hour)
	r.wantKind(BudgetSpent, 1)
	r.wantWaiting(ReasonBudget, 1)
	if n := r.game.runs(); n != 9 {
		t.Errorf("%d runs", n)
	}
	r.control.Resume++
	r.produce(5 * time.Hour)
	r.wantKind(WaitingOver, 1)
	r.wantWaiting(ReasonBudget, 2)
	if n := r.game.runs(); n != 18 {
		t.Errorf("%d runs after Continue", n)
	}
}

// One word of the pilot is worth one budget, counted from the plan that takes it. The first
// complete plan is no second word.
func TestOneContinueIsNeverTwoBudgets(t *testing.T) {
	for _, restart := range []bool{false, true} {
		r := newRig(t, step7(5))
		r.planner.plan.Incomplete = true
		r.tick()
		want := func(when string, runs int) {
			t.Helper()
			if restart {
				r.restart()
			}
			r.produce(2 * time.Hour)
			if n := r.game.runs(); n != runs {
				t.Errorf("restart %v, %s: %d runs, want %d", restart, when, n, runs)
			}
		}
		want("at first", 9)
		r.control.Resume++
		want("after Continue", 18)
		r.planner.plan.Incomplete = false
		want("the first complete plan", 18)
		r.wantOpen(1, "budgetR7")
		r.control.Resume++
		want("after another Continue", 27)
		r.control.Goal = "new"
		want("a new goal", 36)
	}
}

// The other recipes still get their budget from the first complete plan.
func TestAContinueLeavesTheBudgetOfOthers(t *testing.T) {
	r := newRig(t, step7(5), recipe8(1))
	r.game.recipes["8"] = recipe{covered: 0, maxRuns: 50}
	r.planner.plan.Incomplete = true
	r.tick()
	r.produce(time.Hour)
	r.control.Resume++
	r.produce(time.Hour)
	r.planner.plan.Steps, r.planner.plan.Incomplete = []Step{step7(5), recipe8(10)}, false
	r.produce(time.Hour)
	if s := r.Snapshot(); s.Budget["7"] != 18 || s.Budget["8"] != 16 {
		t.Errorf("%+v", s.Budget)
	}
}

// The first complete plan sets the real budget, and that ends the stop too.
func TestACompletePlanEndsAProvisionalStop(t *testing.T) {
	r := newRig(t, step7(5))
	r.planner.plan.Incomplete = true
	r.tick()
	r.produce(time.Hour)
	r.wantOpen(0, "budgetR7")
	r.planner.plan.Incomplete = false
	r.produce(TReplan + Tick)
	r.wantKind(WaitingOver, 1)
	if s := r.Snapshot(); s.Budget["7"] != 18 || s.Rearm {
		t.Errorf("%+v", s)
	}
}

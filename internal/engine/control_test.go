package engine

import (
	"testing"
	"time"
)

func TestFlappingControlDoesNotEndAStop(t *testing.T) {
	for _, off := range []string{StatePaused, StateIdle} {
		r := newRig(t, step7(5))
		for range 1000 {
			r.game.on("start_job", lost(nil))
		}
		for range 30 {
			r.control.State = off
			r.next(Tick)
			r.control.State = StateRunning
			r.run(2*time.Minute - Tick)
		}
		starts := r.game.all("start_job")
		for i, first := range starts {
			n := 0
			for _, c := range starts[i:] {
				if c.at.Sub(first.at) < 10*time.Minute {
					n++
				}
			}
			if n > 3 {
				t.Errorf("%s: %d starts within 10 min", off, n)
			}
		}
	}
}

func TestResumeEndsTheStopOnce(t *testing.T) {
	r := newRig(t, step7(5))
	for range 1000 {
		r.game.on("start_job", lost(nil))
	}
	r.tick()
	r.run(5 * time.Minute)
	r.wantCalls("start_job", 3)
	r.control.Resume = 7
	r.run(3 * Tick)
	r.wantCalls("start_job", 4)
	r.run(4 * time.Minute)
	r.wantCalls("start_job", 6)
	r.restart()
	r.run(4 * time.Minute)
	r.wantCalls("start_job", 6) // The same press does not count again.
	if s := r.Snapshot(); s.Resume != 7 {
		t.Errorf("%+v", s)
	}
}

func TestResumeLetsASpentBudgetBeReportedAgain(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.produce(time.Hour)
	r.wantKind(BudgetSpent, 1)
	r.control.Resume++
	r.produce(time.Hour)
	r.wantKind(BudgetSpent, 2)
	if n := r.game.runs(); n != 18 {
		t.Errorf("%d runs", n)
	}
}

func TestGoal(t *testing.T) {
	r := newRig(t, step7(5))
	r.control.Goal = "a"
	r.tick()
	r.produce(time.Hour)
	if n := r.game.runs(); n != 9 {
		t.Fatalf("%d runs", n)
	}
	// Neither a restart nor the same goal resets the budget.
	r.restart()
	r.produce(time.Hour)
	if n := r.game.runs(); n != 9 || r.Snapshot().Goal != "a" {
		t.Errorf("%d runs after a restart", n)
	}
	// A goal changed while the program was off does.
	r.restart()
	r.control.Goal = "b"
	r.produce(time.Hour)
	if n := r.game.runs(); n != 18 {
		t.Errorf("%d runs after a new goal", n)
	}
	// An empty one is no goal and no change.
	r.control.Goal = ""
	r.produce(time.Hour)
	r.control.Goal = "b"
	r.produce(time.Hour)
	if n := r.game.runs(); n != 18 {
		t.Errorf("%d runs after an empty goal", n)
	}
}

func TestGoalChangedBeforeAnActionStopsIt(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("list_recipes", answer{raw: `{"recipes":[{"recipe_id":7,"max_runs":9,"runs_covered":9}]}`, then: func() { r.control.Goal = "b" }})
	r.tick()
	r.wantCalls("list_recipes", 1)
	r.wantCalls("start_job", 0)
}

func TestLowerResumeMeansNothing(t *testing.T) {
	r := newRig(t, step7(5))
	r.control.Resume = 7
	for range 10 {
		r.game.on("start_job", lost(nil))
	}
	r.tick()
	r.run(5 * time.Minute)
	r.control.Resume = 3
	r.run(4 * time.Minute)
	r.wantCalls("start_job", 3)
}

func TestResumeGrantsOneMorePlan(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.produce(time.Hour)
	if n := r.game.runs(); n != 9 {
		t.Fatalf("%d runs", n)
	}
	// Something else is lacking by now: the pilot's word counts all the same.
	r.planner.plan.Incomplete = true
	r.control.Resume = 1
	r.produce(time.Hour)
	if n := r.game.runs(); n != 18 {
		t.Errorf("%d runs by an incomplete plan", n)
	}
	r.restart()
	r.planner.plan.Incomplete = false // One word is good for one plan, not for this one too.
	r.produce(time.Hour)
	if s := r.Snapshot(); r.game.runs() != 18 || s.Budget["7"] != 18 || s.StartedRuns["7"] != 18 {
		t.Errorf("%d runs, %+v", r.game.runs(), s)
	}
	r.restart()
	r.produce(time.Hour)
	if n := r.game.runs(); n != 18 {
		t.Errorf("%d runs after a restart with the same resume", n)
	}
}

func TestResumeNeverLowersABudget(t *testing.T) {
	r := newRig(t, step7(20))
	r.game.recipes["7"] = recipe{covered: 100, maxRuns: 2}
	r.tick()
	r.planner.plan.Steps = []Step{step7(3)}
	r.control.Resume = 1
	r.after(Tick)
	if s := r.Snapshot(); s.Budget["7"] != 31 {
		t.Errorf("%+v", s.Budget)
	}
}

func TestResumeAsksForAPlanAndCoversEveryRecipe(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.produce(time.Hour)
	r.after(replanSoon)
	r.planner.plan.Steps = []Step{recipe8(2)} // Nothing of recipe 7.
	plans := r.planner.calls
	r.asked, r.replanDue = r.clock.now, false
	r.control.Resume = 1
	r.next(Tick)
	if s := r.Snapshot(); r.planner.calls != plans+1 || s.Budget["7"] != 10 || s.Budget["8"] != 4 {
		t.Errorf("%d plans, %+v", r.planner.calls-plans, s.Budget)
	}
}

func TestNoGoalMakesNoPlanAndIsNotDone(t *testing.T) {
	r := newRig(t)
	if !r.tick() {
		t.Fatal("not done")
	}
	r.control.Goal = ""
	plans := r.planner.calls
	if r.next(Tick) {
		t.Error("done without a goal")
	}
	r.run(2 * TReplan)
	if r.planner.calls != plans {
		t.Errorf("%d plans", r.planner.calls-plans)
	}
}

func TestNoGoal(t *testing.T) {
	r := newRig(t, step7(500))
	r.tick()
	r.wantCalls("start_job", 1)
	r.control.Goal = ""
	r.game.finish("1")
	r.run(25 * time.Minute)
	r.wantCalls("collect_output", 1)
	r.wantCalls("start_job", 1)
	r.wantCalls("stack_all", 0)
	if d := r.wantKind(NoPlan, 3)[0]; d.Text != "no goal" {
		t.Errorf("%+v", d)
	}
	if s := r.Snapshot(); s.Goal != "goal" || s.StartedRuns["7"] != 50 {
		t.Errorf("%+v", s)
	}
	r.control.Goal = "goal" // The same one as before.
	r.after(TAct)
	r.after(TAct)
	r.wantCalls("start_job", 2)
	if s := r.Snapshot(); s.StartedRuns["7"] != 100 {
		t.Errorf("%+v", s)
	}
}

func TestNoGoalFromTheStart(t *testing.T) {
	r := newRig(t)
	r.control.Goal = ""
	if r.run(10 * TReplan); r.after(Tick) {
		t.Error("done without a goal")
	}
	if len(r.game.actions()) != 0 {
		t.Error(r.game.actions())
	}
}

func TestGoalLostBeforeAStartStopsIt(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("list_recipes", answer{raw: `{"recipes":[{"recipe_id":7,"max_runs":9,"runs_covered":9}]}`, then: func() { r.control.Goal = "" }})
	r.tick()
	r.wantCalls("list_recipes", 1)
	r.wantCalls("start_job", 0)
}

// The site may have lost some presses, or the pilot has another account now.
func TestLowerResumeIsTheNewBaseline(t *testing.T) {
	r := newRig(t, step7(5))
	r.control.Resume = 7
	r.tick()
	r.produce(time.Hour)
	if n := r.game.runs(); n != 9 {
		t.Fatalf("%d runs", n)
	}
	r.control.Resume = 3
	r.produce(time.Hour)
	if n, s := r.game.runs(), r.Snapshot(); n != 9 || s.Resume != 3 || s.Rearm {
		t.Errorf("%d runs, %+v", n, s)
	}
	r.restart()
	r.control.Resume = 4
	r.produce(time.Hour)
	if n := r.game.runs(); n != 18 {
		t.Errorf("%d runs after the next press", n)
	}
}

func TestLowerResumeLetsNothingGoOnInAnotherShip(t *testing.T) {
	r, _, _ := boarded(t)
	r.control.Resume = 5
	r.run(time.Minute)
	r.control.Resume = 2
	r.run(time.Minute)
	r.wantCalls("start_job", 1)
	r.control.Resume = 3
	r.run(time.Minute)
	r.wantCalls("start_job", 2)
}

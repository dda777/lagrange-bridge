package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestPauseDuringPlanning(t *testing.T) {
	r := newRig(t)
	r.planner.ask = func(json.RawMessage) Plan {
		r.control.State = StatePaused
		return Plan{Steps: []Step{step7(5)}}
	}
	r.once()
	r.after(Tick)
	r.wantCalls("start_job", 0)
}

func TestJobReplacedDuringPlanning(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.run(TReplan - Tick)
	r.game.finish("1")
	r.planner.ask = func(json.RawMessage) Plan {
		r.put("1", job("777", "7", "ready", 5, true))()
		return Plan{}
	}
	r.next(2 * Tick)
	r.run(2 * Tick)
	r.wantCalls("collect_output", 0)
	r.wantKind(ForeignJob, 1)
}

func TestControlIsReadBeforeEveryAction(t *testing.T) {
	for name, change := range map[string]func(*rig){
		"paused":   func(r *rig) { r.control.State = StatePaused },
		"excluded": func(r *rig) { r.control.Excluded = map[string]bool{"1": true} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.on("list_recipes", answer{raw: `{"recipes":[{"recipe_id":7,"max_runs":9,"runs_covered":9}]}`, then: func() { change(r) }})
			r.tick()
			r.wantCalls("list_recipes", 1)
			r.wantCalls("start_job", 0)
		})
	}
}

func TestOldPlanStartsNothing(t *testing.T) {
	r := newRig(t, step7(50))
	r.game.module("1").online = false
	r.tick()
	r.control.State = StateIdle
	r.after(3 * time.Hour)
	r.planner.err = errDown
	r.control.State = StateRunning
	r.game.module("1").online = true
	r.run(9 * time.Minute)
	r.wantCalls("start_job", 0)
	r.wantKind(NoPlan, 1)
}

func TestPlanExpiresWhileThePlannerIsDown(t *testing.T) {
	r := newRig(t, step7(500))
	r.tick()
	r.planner.err = errDown
	r.run(2 * TReplan)
	r.game.finish("1")
	r.run(3 * TAct)
	r.wantCalls("collect_output", 1)
	r.wantCalls("start_job", 1)
	r.wantKind(NoPlan, 1)
	r.planner.err = nil
	r.run(replanSoon + 2*Tick)
	r.wantCalls("start_job", 2)
}

func TestLeavingAPauseDropsTheSteps(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.module("1").online = false
	r.tick()
	r.control.State = StatePaused
	r.after(Tick)
	r.control.State = StateRunning
	r.game.module("1").online = true
	r.planner.err = errDown
	r.run(TRecheck)
	r.wantCalls("start_job", 0)
}

func TestRefusalsKeepTheStacksOfThePlan(t *testing.T) {
	for _, reason := range []string{"offline", "missing_input", "refused", "no_run"} {
		r := newRig(t, step7(5, "31"))
		r.game.on("start_job", answer{raw: gameError(reason, "")})
		r.tick()
		r.run(TRecheck + 2*Tick)
		if c := r.wantCalls("start_job", 2)[1]; string(c.args["item_ids"]) != "[31]" {
			t.Error(reason, c)
		}
	}
}

func TestRestOfAStepGoesWithoutTheRefusedStacks(t *testing.T) {
	r := newRig(t, step7(80, "31"))
	r.game.on("start_job", answer{raw: gameError("not_an_input", "")})
	r.tick()
	r.planner.err = errDown
	r.produce(TRecheck + 5*TAct)
	calls := r.game.all("start_job")
	if len(calls) < 3 {
		t.Fatal(calls)
	}
	for _, c := range calls[1:3] {
		if _, ok := c.args["item_ids"]; ok {
			t.Error(c)
		}
	}
	// A plan made after that start brings stacks again.
	r = newRig(t, step7(80, "31"))
	r.game.on("start_job", answer{raw: gameError("not_an_input", "")})
	r.tick()
	r.run(TRecheck - 2*Tick)
	r.planner.plan.Steps = []Step{step7(80, "32")}
	r.asked = time.Time{}
	r.run(3 * Tick)
	if c := r.wantCalls("start_job", 2)[1]; c.args["item_ids"] != nil {
		t.Error(c)
	}
	r.run(TRecheck)
	r.game.finish("1")
	r.run(5 * Tick)
	if c := r.wantCalls("start_job", 3)[2]; string(c.args["item_ids"]) != "[32]" {
		t.Error(c)
	}
}

func TestStepWithBadIDsIsDropped(t *testing.T) {
	for _, bad := range []Step{step7(5, "x"), {ModuleID: "1", RecipeID: "y", Runs: 1}} {
		r := newRig(t, bad, Step{ModuleID: "1", RecipeID: "8", Runs: 1})
		r.game.recipes["8"] = recipe{covered: 9, maxRuns: 5}
		r.tick()
		r.run(TRecheck)
		r.wantKind(DroppedStep, 1)
		if c := r.wantCalls("start_job", 1)[0]; string(c.args["recipe_id"]) != "8" {
			t.Error(c)
		}
	}
}

func TestStepWithBadIDsCostsNoAction(t *testing.T) {
	r := newRig(t, step7(5, "x"))
	r.tick()
	r.wantKind(DroppedStep, 1)
	if r.NotBefore().After(r.clock.now) {
		t.Error("the next action has to wait")
	}
}

func TestStackAllIsFollowedByAPlan(t *testing.T) {
	r := newRig(t, step7(5))
	r.stacked = r.clock.now.Add(-TStack)
	r.game.module("1").online = false
	r.tick()
	plans := r.planner.calls
	r.after(TAct)
	r.wantCalls("stack_all", 1)
	r.game.module("1").online = true
	r.after(TAct)
	if r.planner.calls != plans+1 {
		t.Errorf("%d plans", r.planner.calls)
	}
}

func TestNotDoneWithAnOpenAttempt(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(nil))
	r.tick()
	r.planner.plan.Steps = nil
	if r.after(TCalm) || !r.planned || len(r.steps) != 0 {
		t.Error("done with a start in doubt")
	}
	r.run(DefaultUnconfirmedFor)
	if !r.after(Tick) {
		t.Error("not done")
	}
}

func TestClockJump(t *testing.T) {
	for _, jump := range []time.Duration{-time.Hour, -time.Second, 11 * time.Minute, 24 * time.Hour} {
		t.Run(fmt.Sprint(jump), func(t *testing.T) {
			r := newRig(t, step7(50))
			r.game.module("1").online = false
			r.tick()
			r.game.module("1").online = true
			plans := r.planner.calls
			r.clock.now = r.clock.now.Add(jump)
			r.once()
			if r.planner.calls != plans+1 || len(r.game.actions()) != 0 {
				t.Errorf("%d plans, %v", r.planner.calls, r.game.actions())
			}
			r.run(3 * TAct)
			r.wantCalls("start_job", 1)
		})
	}
}

func TestClockJumpBackDoesNotFreezeTheEngine(t *testing.T) {
	r := newRig(t, step7(500))
	r.tick()
	r.game.on("list_industry", lost(nil))
	r.clock.now = r.clock.now.Add(Tick)
	_, _ = r.Tick(context.Background())
	r.game.finish("1")
	r.clock.now = r.clock.now.Add(-5 * time.Hour)
	r.run(TCalmMax + 3*Tick)
	r.wantCalls("collect_output", 1)
}

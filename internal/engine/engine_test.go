package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

func step7(runs int, items ...string) Step {
	return Step{ModuleID: "1", RecipeID: "7", Runs: runs, Name: "Lens", ItemIDs: items}
}

func TestReadyJobIsCollected(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	r.after(TAct)
	if c := r.wantCalls("collect_output", 1); string(c[0].args["module_id"]) != "1" {
		t.Error(c)
	}
	if d := r.wantKind(Collected, 1)[0]; d.ModuleID != "1" || d.Recipe != "R7" || d.Runs != 5 || d.At != r.clock.now {
		t.Errorf("%+v", d)
	}
	r.run(TAct)
	r.wantKind(Collected, 1)
}

func TestNothingMadeCountsAsCollected(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	r.game.on("collect_output", answer{raw: gameError("nothing_made", "")})
	r.after(TAct)
	r.wantKind(Collected, 1)
}

func TestLostCollectIsConfirmedByState(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	r.game.on("collect_output", answer{err: gp.ErrTimeout, then: func() { r.game.module("1").job = "" }})
	r.after(TAct)
	r.wantKind(Collected, 0)
	r.after(TCalm)
	r.after(Tick)
	r.wantKind(Collected, 0) // One reading, or two, may lack a job that is there.
	r.after(Tick)
	r.wantKind(Collected, 1)
	r.wantCalls("collect_output", 1)
}

func TestRunningOrPausedJobIsNotCollected(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.run(2 * TAct)
	r.game.module("1").job = strings.Replace(r.game.module("1").job, "running", "paused", 1)
	r.run(2 * TAct)
	r.wantCalls("collect_output", 0)
	r.wantCalls("start_job", 1)
	r.wantKind(Stuck, 1)
}

func TestLostStartIsConfirmedByState(t *testing.T) {
	for name, a := range map[string]answer{
		"pipe_error": {raw: `{"code":"pipe_error"}`},
		"timeout":    {err: gp.ErrTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			a.then = func() { r.game.module("1").job = job("50", "7", "running", 5, true) }
			r.game.on("start_job", a)
			r.tick()
			r.wantKind(StartUnconfirmed, 1)
			r.wantKind(Started, 0)
			r.planner.plan.Steps = nil
			step := r.steps[0]
			r.after(TCalm)
			r.wantKind(Started, 1)
			r.wantKind(ForeignJob, 0)
			if step.left != 0 {
				t.Errorf("%d runs left", step.left)
			}
			r.game.finish("1")
			r.run(2 * TAct)
			r.wantCalls("start_job", 1)
			r.wantCalls("collect_output", 1)
		})
	}
}

func TestLostStartThatDidNotHappenIsStartedAgain(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", answer{err: gp.ErrTimeout})
	r.tick()
	r.after(TCalm)
	r.after(Tick)
	r.wantCalls("start_job", 2)
	r.wantKind(Started, 1)
}

func TestUnconfirmedStartDoesNotClaimOtherJobs(t *testing.T) {
	for name, other := range map[string]string{
		"other recipe": job("50", "8", "running", 5, true),
		"more runs":    job("50", "7", "running", 6, true),
		"other pilot":  job("50", "7", "running", 5, false),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.on("start_job", answer{err: gp.ErrTimeout, then: func() { r.game.module("1").job = other }})
			r.tick()
			r.after(TCalm)
			r.wantKind(ForeignJob, 1)
			r.wantKind(Started, 0)
		})
	}
}

func TestUnconfirmedStartIsForgottenOnceTheModuleStaysFree(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", answer{err: gp.ErrTimeout})
	r.tick()
	r.control.State = StatePaused
	r.run(DefaultUnconfirmedFor + Tick)
	r.game.module("1").job = job("50", "7", "running", 5, true)
	r.after(Tick)
	r.wantKind(ForeignJob, 1)
}

func TestNotStartedProcessIsACleanFailure(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", answer{err: gp.ErrNotStarted})
	r.tick()
	r.wantKind(StartUnconfirmed, 0)
	r.after(TAct)
	r.wantCalls("start_job", 2)
}

func TestNotAnInput(t *testing.T) {
	r := newRig(t, step7(5, "31", "32"))
	r.game.on("start_job", answer{raw: gameError("not_an_input", "")})
	r.tick()
	began := r.clock.now
	if got := string(r.wantCalls("start_job", 1)[0].args["item_ids"]); got != "[31,32]" {
		t.Error(got)
	}
	r.after(Tick) // Not sooner than any other action.
	r.wantCalls("start_job", 1)
	r.run(2 * Tick)
	c := r.wantCalls("start_job", 2)[1]
	if _, ok := c.args["item_ids"]; ok || c.at.Sub(began) < TAct || string(c.args["runs"]) != "5" {
		t.Errorf("%v after %v", c, c.at.Sub(began))
	}
	// The rest of the plan holds.
	r.run(replanSoon)
	if r.planner.calls != 1 {
		t.Errorf("%d plans", r.planner.calls)
	}
}

func TestTooManyRunsIsRepeatedOnceWithTheLimit(t *testing.T) {
	r := newRig(t, step7(20))
	refusal := answer{raw: gameError("too_many_runs", `,"max_runs":8`)}
	r.game.on("start_job", refusal, answer{raw: gameError("too_many_runs", `,"max_runs":3`)})
	r.tick()
	r.after(TAct)
	if c := r.wantCalls("start_job", 2); string(c[0].args["runs"]) != "20" || string(c[1].args["runs"]) != "8" {
		t.Error(c)
	}
	r.after(TAct)
	r.after(TAct)
	r.wantCalls("start_job", 2)
}

func TestTooManyRunsThenStarted(t *testing.T) {
	r := newRig(t, step7(20))
	r.game.on("start_job", answer{raw: gameError("too_many_runs", `,"max_runs":8.0`)})
	r.tick()
	r.after(TAct)
	if r.wantKind(Started, 1)[0].Runs != 8 || r.steps[0].left != 12 {
		t.Errorf("%+v, %d left", r.feed, r.steps[0].left)
	}
}

func TestTooManyRunsWithoutTheLimitIsNotRepeated(t *testing.T) {
	r := newRig(t, step7(20))
	r.game.on("start_job", answer{raw: gameError("too_many_runs", "")})
	r.tick()
	r.after(TAct)
	r.after(TAct)
	r.wantCalls("start_job", 1)
}

func TestForeignJobIsLeftAlone(t *testing.T) {
	for name, mine := range map[string]bool{"started by you": true, "by another pilot": false} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.tick()
			r.planner.plan.Steps = []Step{step7(5)}
			r.game.module("1").job = job("50", "7", "running", 5, mine)
			r.run(TReplan)
			r.game.finish("1")
			r.run(TReplan)
			if d := r.wantKind(ForeignJob, 1)[0]; d.ModuleID != "1" || d.Runs != 5 {
				t.Errorf("%+v", d)
			}
			for _, c := range r.game.actions() {
				if c.command != "stack_all" {
					t.Error(c)
				}
			}
			if r.steps[0].left != 5 {
				t.Error("counted against the plan")
			}
		})
	}
}

func TestJobsAtTheFirstReading(t *testing.T) {
	for _, c := range []struct {
		adopt, mine bool
		collects    int
	}{{false, true, 0}, {true, true, 1}, {true, false, 0}} {
		t.Run(fmt.Sprintf("%+v", c), func(t *testing.T) {
			r := newRig(t)
			r.Config.AdoptRunning = c.adopt
			r.game.module("1").job = job("50", "7", "ready", 5, c.mine)
			r.tick()
			r.wantCalls("collect_output", c.collects)
			r.wantKind(ForeignJob, 1-c.collects)
		})
	}
}

func TestAdoptionIsForTheFirstReadingOnly(t *testing.T) {
	r := newRig(t)
	r.Config.AdoptRunning = true
	r.tick()
	r.game.module("1").job = job("50", "7", "ready", 5, true)
	r.after(TAct)
	r.wantKind(ForeignJob, 1)
	r.wantCalls("collect_output", 0)
}

func TestActionsKeepTheirDistance(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.modules = append(r.game.modules, &facility{id: "2", name: "Printer", online: true}, &facility{id: "3", name: "Printer", online: true})
	r.planner.plan.Steps = append(r.planner.plan.Steps, Step{ModuleID: "2", RecipeID: "7", Runs: 1}, Step{ModuleID: "3", RecipeID: "7", Runs: 1})
	r.tick()
	if got := r.NotBefore(); got != r.clock.now.Add(TAct) {
		t.Error(got)
	}
	for range 60 {
		r.after(time.Second)
	}
	calls := r.wantCalls("start_job", 3)
	for i, c := range calls[1:] {
		if gap := c.at.Sub(calls[i].at); gap != TAct {
			t.Errorf("gap %v", gap)
		}
	}
}

func TestOneActionPerTick(t *testing.T) {
	r := newRig(t, step7(5), Step{ModuleID: "2", RecipeID: "7", Runs: 1})
	r.game.modules = append(r.game.modules, &facility{id: "2", name: "Printer", online: true})
	r.tick()
	if got := r.game.actions(); len(got) != 1 {
		t.Error(got)
	}
	r.after(TAct)
	if got := r.game.actions(); len(got) != 2 || string(got[1].args["module_id"]) != "2" {
		t.Error(got)
	}
}

func TestShortJobsDoNotStarveOtherModules(t *testing.T) {
	r := newRig(t, step7(500), Step{ModuleID: "2", RecipeID: "7", Runs: 1})
	r.game.modules = append(r.game.modules, &facility{id: "2", name: "Printer", online: true})
	r.tick()
	r.game.finish("1")
	r.after(TAct)
	if c := r.wantCalls("start_job", 2); string(c[1].args["module_id"]) != "2" {
		t.Error(c)
	}
}

func TestCalmDownDoublesAndResets(t *testing.T) {
	r := newRig(t)
	r.tick()
	fail := answer{raw: `{"code":"pipe_error"}`}
	r.game.on("list_industry", fail, fail, answer{err: gp.ErrTimeout}, fail)
	r.clock.now = r.clock.now.Add(Tick)
	for _, pause := range []time.Duration{30, 60, 120, 120} {
		pause *= time.Second
		if _, err := r.Tick(context.Background()); err == nil {
			t.Fatal("no error")
		}
		if got := r.NotBefore().Sub(r.clock.now); got != pause {
			t.Fatalf("pause %v, want %v", got, pause)
		}
		before := len(r.game.calls)
		r.after(pause - time.Second)
		if len(r.game.calls) != before {
			t.Fatal("a call during the pause")
		}
		r.clock.now = r.clock.now.Add(time.Second)
	}
	r.wantKind(Errors, 1)
	r.tick()
	r.game.on("list_industry", fail)
	_, _ = r.Tick(context.Background())
	if got := r.NotBefore().Sub(r.clock.now); got != TCalm {
		t.Errorf("pause %v after a success", got)
	}
}

func TestLostActionStopsTheTick(t *testing.T) {
	r := newRig(t, step7(5))
	r.stacked = time.Time{}
	r.game.on("stack_all", answer{err: gp.ErrTimeout})
	r.tick()
	if last := r.game.calls[len(r.game.calls)-1]; last.command != "stack_all" || r.NotBefore().Sub(r.clock.now) != TCalm {
		t.Error(r.game.calls)
	}
}

func TestStackAllAtMostOncePerTStack(t *testing.T) {
	r := newRig(t)
	r.stacked = time.Time{}
	r.game.on("stack_all", answer{raw: gameError("refused", "")})
	r.tick()
	r.wantCalls("stack_all", 1)
	r.wantKind(StackRefused, 1)
	r.run(3 * TStack)
	calls := r.game.all("stack_all")
	if len(calls) < 3 {
		t.Fatal(calls)
	}
	for i, c := range calls[1:] {
		if c.at.Sub(calls[i].at) < TStack {
			t.Errorf("%v apart", c.at.Sub(calls[i].at))
		}
	}
}

func TestDestinationFull(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	full := answer{raw: gameError("refused", `,"text":"DestinationFull"`)}
	r.game.on("collect_output", full, full)
	r.after(TAct)
	r.run(TRecheck - 2*Tick)
	r.wantCalls("collect_output", 1)
	r.run(3 * Tick)
	r.wantCalls("collect_output", 2)
	r.wantKind(CargoFull, 1)
	r.wantKind(Collected, 0)
}

// A full hold is not a failure, however long it stays full.
func TestAFullHoldIsNeverReportedAsErrors(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	full := answer{raw: gameError("refused", `,"text":"DigitalChemistryJobError_DestinationFull"`)}
	r.game.on("collect_output", full, full, full, full, full, full)
	r.after(TAct)
	r.run(4*TRecheck + 10*Tick)
	r.wantCalls("collect_output", 6)
	r.wantKind(CargoFull, 1)
	r.wantKind(Errors, 0)
}

func TestPausedReadsOnly(t *testing.T) {
	r := newRig(t, step7(5))
	r.stacked = time.Time{}
	r.Config.AdoptRunning = true
	r.game.modules = append(r.game.modules, &facility{id: "2", name: "Printer", online: true, job: job("50", "7", "ready", 1, true)})
	r.control.State = StatePaused
	r.tick()
	r.run(TStack)
	if got := r.game.actions(); len(got) != 0 || len(r.game.calls) == 0 {
		t.Error(got)
	}
	r.control.State = StateRunning
	r.after(Tick)
	if got := r.game.actions(); len(got) != 1 {
		t.Error(got)
	}
	r.wantKind(Stuck, 0)
}

func TestIdleDoesNothing(t *testing.T) {
	r := newRig(t, step7(5))
	for _, state := range []string{StateIdle, "", "other"} {
		r.control.State = state
		if r.after(Tick) || len(r.game.calls) != 0 || r.planner.calls != 0 {
			t.Error(state, r.game.calls)
		}
	}
	r.Engine.Control = nil
	if r.after(Tick) || len(r.game.calls) != 0 {
		t.Error("without a control")
	}
}

func TestExcludedModules(t *testing.T) {
	r := newRig(t, step7(5), Step{ModuleID: "2", RecipeID: "7", Runs: 1})
	r.Config.AdoptRunning = true
	r.game.modules = append(r.game.modules, &facility{id: "2", name: "Printer", online: true, job: job("50", "7", "ready", 1, true)})
	r.control.Excluded = map[string]bool{"1": true, "2": true}
	r.tick()
	r.run(TStuck / 2)
	if got := r.game.actions(); len(got) != 0 {
		t.Error(got)
	}
	r.wantKind(ForeignJob, 0)
	if !strings.Contains(string(r.planner.industry), `"name":""`) || strings.Contains(string(r.planner.industry), "Printer") {
		t.Errorf("%s", r.planner.industry)
	}
	r.control.Excluded = map[string]bool{"2": true}
	r.after(Tick)
	r.wantCalls("start_job", 1)
}

func TestExclusionLeavesAnOwnJobAlone(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	r.control.Excluded = map[string]bool{"1": true}
	r.run(TRecheck)
	r.wantCalls("collect_output", 0)
	r.control.Excluded = nil
	r.after(Tick)
	r.wantCalls("collect_output", 1)
}

func TestChangedGoalReplacesTheSteps(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.recipes["7"] = recipe{covered: 0, maxRuns: 5}
	r.game.recipes["8"] = recipe{covered: 9, maxRuns: 5}
	r.tick()
	r.planner.plan.Steps = []Step{{ModuleID: "1", RecipeID: "8", Runs: 2}}
	r.after(Tick)
	r.wantCalls("start_job", 0)
	r.control.Goal = "new"
	r.after(Tick)
	if c := r.wantCalls("start_job", 1); string(c[0].args["recipe_id"]) != "8" || len(r.steps) != 1 {
		t.Error(c)
	}
	r.wantKind(Replanned, 2)
}

func TestOldStepsStayWhenThePlannerFails(t *testing.T) {
	r := newRig(t, step7(60))
	r.tick()
	r.planner.err = errors.New("/home/somebody: down")
	r.run(TReplan + Tick)
	if len(r.steps) != 1 {
		t.Error("steps lost")
	}
	if d := r.wantKind(Errors, 1)[0]; strings.Contains(d.Text, "somebody") {
		t.Error(d.Text)
	}
	calls := r.planner.calls
	r.run(replanSoon + Tick)
	if r.planner.calls != calls+1 {
		t.Errorf("%d more plans", r.planner.calls-calls)
	}
	r.control.Goal = "new"
	r.after(Tick)
	if len(r.steps) != 0 {
		t.Error("the steps of the old goal stay")
	}
}

func TestWriterClaim(t *testing.T) {
	r := newRig(t, step7(5))
	w := &fakeWriter{game: r.game, claimErr: ErrWriterBusy, status: WriterStatus{Required: true}}
	r.Writer = w
	r.tick()
	if len(r.game.actions()) != 0 || r.steps[0].left != 5 {
		t.Fatal("acted without the claim")
	}
	w.claimErr = nil
	r.after(Tick)
	r.wantCalls("start_job", 1)
	if got := fmt.Sprint(w.log); got != "[claim@0 release@1]" {
		t.Error(got)
	}
	r.game.finish("1")
	w.status.Required = false
	r.after(TAct)
	r.wantCalls("collect_output", 1)
	if len(w.log) != 2 {
		t.Error("claimed without need", w.log)
	}
}

func TestNoActionWhileTheWriterStatusIsBad(t *testing.T) {
	r := newRig(t, step7(5))
	w := &fakeWriter{game: r.game, failing: true}
	r.Writer = w
	r.tick()
	r.run(3 * Tick)
	r.wantKind(Errors, 1)
	w.failing, w.status.Draining = false, true
	r.after(Tick)
	if got := r.game.actions(); len(got) != 0 {
		t.Error(got)
	}
}

func TestLargeStringIDsRoundTrip(t *testing.T) {
	raw := json.RawMessage(`{"printOrder":[{"module":"Nursery #9223372036854775001","item":"Shell","recipeId":7,"runs":1,"itemIds":["9223372036854775003",720000000100]}]}`)
	plan, err := ParsePlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, plan.Steps...)
	r.game.modules = []*facility{{id: `"9223372036854775001"`, name: "Nursery", online: true}}
	r.tick()
	args := r.wantCalls("start_job", 1)[0].args
	if string(args["module_id"]) != `"9223372036854775001"` || string(args["item_ids"]) != `["9223372036854775003",720000000100]` || string(args["recipe_id"]) != "7" {
		t.Errorf("%s %s %s", args["module_id"], args["item_ids"], args["recipe_id"])
	}
}

func TestStepWithoutInputWaits(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.recipes["7"] = recipe{covered: 0, maxRuns: 5}
	r.tick()
	r.wantCalls("start_job", 0)
	if d := r.wantKind(WaitingInput, 1)[0]; d.ModuleID != "1" || !strings.Contains(d.Text, "Ore") {
		t.Errorf("%+v", d)
	}
	r.run(TRecheck - Tick)
	r.wantCalls("list_recipes", 1)
	r.game.recipes["7"] = recipe{covered: 5, maxRuns: 5}
	r.run(2 * Tick)
	r.wantCalls("start_job", 1)
}

func TestWaitingTooLongIsStuck(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.recipes["7"] = recipe{covered: 0, maxRuns: 5}
	r.tick()
	r.run(TStuck - Tick)
	r.wantKind(Stuck, 0)
	r.run(5 * Tick)
	r.wantKind(Stuck, 1)
}

func TestOverdueJobIsStuck(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.run(TStuck)
	r.wantKind(Stuck, 0)
	r.run(time.Minute + 2*Tick)
	r.wantKind(Stuck, 1)
}

func TestFreeModuleWithWorkIsStuck(t *testing.T) {
	r := newRig(t, step7(5))
	for range 20 {
		r.game.on("start_job", answer{raw: gameError("busy", "")})
	}
	r.tick()
	r.run(TIdle - Tick)
	r.wantKind(Stuck, 0)
	r.run(4 * Tick)
	r.wantKind(Stuck, 1)
}

func TestFullyCoveredStepGoesFirst(t *testing.T) {
	r := newRig(t, Step{ModuleID: "1", RecipeID: "9", Runs: 2}, step7(5), Step{ModuleID: "1", RecipeID: "8", Runs: 2})
	r.game.recipes = map[string]recipe{"9": {covered: 0, maxRuns: 5}, "7": {covered: 3, maxRuns: 5}, "8": {covered: 2, maxRuns: 5}}
	r.tick()
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["recipe_id"]) != "8" {
		t.Error(c)
	}
	r = newRig(t, step7(5))
	r.game.recipes["7"] = recipe{covered: 3, maxRuns: 5}
	r.tick()
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["runs"]) != "3" {
		t.Error(c)
	}
}

func TestRunsStayWithinTheRecipeLimit(t *testing.T) {
	r := newRig(t, step7(120))
	r.tick()
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["runs"]) != "50" || r.steps[0].left != 70 {
		t.Error(c, r.steps[0].left)
	}
}

func TestFewerRunsStartedThanAsked(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", answer{raw: `{"job_id":50,"runs":2.0,"runs_requested":5,"note":"n"}`, then: func() {
		r.game.module("1").job = job("50", "7", "running", 2, true)
	}})
	r.tick()
	r.after(Tick)
	if r.wantKind(Started, 1)[0].Runs != 2 || r.steps[0].left != 3 {
		t.Errorf("%+v %d", r.feed, r.steps[0].left)
	}
	r.wantKind(ForeignJob, 0)
}

func TestOfflineModuleIsNotStarted(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.module("1").online = false
	r.tick()
	r.wantCalls("start_job", 0)
}

func TestUnknownModuleStepIsDropped(t *testing.T) {
	r := newRig(t, Step{ModuleID: "99", RecipeID: "7", Runs: 1, Name: "Lens"})
	if r.tick() {
		t.Error("done although a step was dropped")
	}
	if len(r.game.actions()) != 0 || len(r.steps) != 0 {
		t.Error(r.game.calls)
	}
	if d := r.wantKind(DroppedStep, 1)[0]; d.ModuleID != "99" || d.Recipe != "Lens" {
		t.Errorf("%+v", d)
	}
}

func TestUnknownRecipeStepIsDropped(t *testing.T) {
	r := newRig(t, Step{ModuleID: "1", RecipeID: "404", Runs: 1}, step7(5))
	r.tick()
	r.wantKind(DroppedStep, 1)
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["recipe_id"]) != "7" {
		t.Error(c)
	}
}

func TestBadIDsNeverReachTheGame(t *testing.T) {
	// The fake game fails the test on a call the allow list refuses.
	r := newRig(t, step7(5, "x", "-1"))
	r.tick()
	r.wantCalls("start_job", 0)
}

func TestDone(t *testing.T) {
	r := newRig(t, step7(5))
	if r.tick() {
		t.Error("done at the start")
	}
	r.game.finish("1")
	r.planner.plan.Steps = nil
	if r.after(TAct) {
		t.Error("done before a new plan")
	}
	r.run(TReplan)
	if !r.after(Tick) {
		t.Errorf("not done: %+v", r.feed)
	}
}

func TestPlanMadeDuringAJobIsCheckedAgain(t *testing.T) {
	r := newRig(t)
	r.Config.AdoptRunning = true
	r.game.module("1").job = job("50", "7", "ready", 1, true)
	if r.tick() {
		t.Error("done by a plan that counted on a job")
	}
	r.after(replanSoon + time.Second)
	if r.planner.calls != 2 {
		t.Errorf("%d plans", r.planner.calls)
	}
	if !r.after(Tick) {
		t.Error("not done")
	}
}

func TestNotDoneWhileThePlanLeavesWorkOut(t *testing.T) {
	for _, plan := range []Plan{{Skipped: 1}, {Missing: []string{"Water"}}} {
		r := newRig(t)
		r.planner.plan = plan
		if r.tick() {
			t.Errorf("done: %+v", plan)
		}
	}
}

func TestCancelledContext(t *testing.T) {
	r := newRig(t, step7(5))
	r.once()
	ctx, cancel := context.WithCancel(context.Background())
	r.game.on("start_job", answer{err: context.Canceled, then: cancel})
	if _, err := r.Tick(ctx); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	r.wantKind(StartUnconfirmed, 1)
	before := len(r.game.calls)
	r.clock.now = r.clock.now.Add(time.Hour)
	if _, err := r.Tick(ctx); !errors.Is(err, context.Canceled) || len(r.game.calls) != before {
		t.Error(err, r.game.calls)
	}
}

func TestRealReplies(t *testing.T) {
	industry, err := os.ReadFile("testdata/list_industry.json")
	if err != nil {
		t.Fatal(err)
	}
	recipes, err := os.ReadFile("testdata/list_recipes_one.json")
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, Step{ModuleID: "700000000001", RecipeID: "28", Runs: 30})
	r.game.on("list_industry", answer{raw: string(industry)}, answer{raw: string(industry)})
	r.game.on("list_recipes", answer{raw: string(recipes)})
	r.game.on("start_job", answer{raw: `{"job_id":710000000003,"runs":4.0,"recipe":"Hoarfrost"}`})
	r.tick()
	if c := r.wantCalls("start_job", 1)[0]; c.String() != `start_job{"module_id":700000000001,"recipe_id":28,"runs":4}` {
		t.Error(c)
	}
	r.wantKind(ForeignJob, 2)
}

func TestCancelledJobIsNotReportedAsCollected(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.after(Tick)
	r.game.module("1").job = ""
	r.run(replanSoon)
	r.wantKind(Collected, 0)
	if r.planner.calls != 2 {
		t.Errorf("%d plans", r.planner.calls)
	}
}

func TestLateReadingDoesNotReportACollectionTwice(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	r.game.on("collect_output", answer{raw: `{"items":[]}`}, answer{raw: gameError("nothing_made", "")})
	r.after(TAct)
	r.after(TAct)
	r.wantCalls("collect_output", 2)
	r.wantKind(Collected, 1)
}

func TestPauseDoesNotCountAsWaiting(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.recipes["7"] = recipe{covered: 0, maxRuns: 5}
	r.tick()
	r.control.State = StatePaused
	r.run(2 * TStuck)
	r.control.State = StateRunning
	r.run(5 * Tick)
	r.wantKind(Stuck, 0)
}

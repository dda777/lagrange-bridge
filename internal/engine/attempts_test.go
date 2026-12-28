package engine

import (
	"errors"
	"testing"
	"time"
)

var errDown = errors.New("down")

func lost(then func()) answer { return answer{raw: `{"code":"pipe_error"}`, then: then} }

func (r *rig) put(module, job string) func() {
	return func() { r.game.module(module).job = job }
}

func on(module string, runs int) Step {
	return Step{ModuleID: module, RecipeID: "7", Runs: runs}
}

func recipe8(runs int) Step { return Step{ModuleID: "1", RecipeID: "8", Runs: runs} }

// A start is lost, the plan moves the step to another module, then the job
// of the lost start appears.
func TestLostStartHoldsItsRecipeInEveryModule(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.game.on("start_job", lost(nil))
	r.tick()
	r.planner.plan.Steps = []Step{on("2", 5)}
	r.next(TCalm)
	r.planner.plan.Steps = nil
	r.put("1", job("50", "7", "running", 5, true))()
	r.after(Tick)
	r.run(TReplan / 2)
	r.wantCalls("start_job", 1)
	r.wantKind(Started, 1)
	r.wantKind(ForeignJob, 0)
}

func TestLostStartIsRepeatedAfterFreeReadingsAndAPlan(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(nil))
	r.tick()
	r.next(TCalm)
	r.next(Tick)
	r.wantCalls("start_job", 1)
	r.next(Tick) // The third one.
	r.wantCalls("start_job", 2)

	r = newRig(t, step7(5))
	r.game.on("start_job", lost(nil))
	r.tick()
	r.planner.err = errDown
	r.run(DefaultUnconfirmedFor - 2*Tick)
	r.wantCalls("start_job", 1)
	r.run(5 * Tick)
	r.wantCalls("start_job", 2)
}

func TestLostStartDoesNotHoldOtherRecipes(t *testing.T) {
	r := newRig(t, step7(5), recipe8(2))
	r.game.recipes["8"] = recipe{covered: 9, maxRuns: 5}
	r.game.on("start_job", lost(nil))
	r.tick()
	r.planner.err = errDown // Without a new plan the lost start stays in doubt.
	r.after(TCalm)
	if c := r.wantCalls("start_job", 2)[1]; string(c.args["recipe_id"]) != "8" {
		t.Error(c)
	}
}

func TestEveryLostStartOfAModuleIsRemembered(t *testing.T) {
	r := newRig(t, step7(5), recipe8(2))
	r.game.recipes["8"] = recipe{covered: 9, maxRuns: 5}
	r.game.on("start_job", lost(nil), lost(r.put("1", job("50", "7", "running", 5, true))))
	r.tick()
	r.planner.err = errDown
	r.after(TCalm)
	if c := r.wantCalls("start_job", 2)[1]; string(c.args["recipe_id"]) != "8" {
		t.Error(c)
	}
	r.run(TCalm)
	r.wantKind(ForeignJob, 0)
	if d := r.wantKind(Started, 1)[0]; d.Recipe != "R7" {
		t.Errorf("%+v", d)
	}
	r.game.finish("1")
	r.run(2 * TCalm)
	r.wantCalls("collect_output", 1)
}

func TestPlanForAnotherRecipeDoesNotHideALostStart(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.recipes["8"] = recipe{covered: 9, maxRuns: 5}
	r.game.on("start_job", lost(nil), lost(r.put("1", job("50", "7", "running", 5, true))))
	r.tick()
	r.planner.plan.Steps = []Step{recipe8(2)}
	r.run(TCalm + 2*Tick)
	if c := r.wantCalls("start_job", 2)[1]; string(c.args["recipe_id"]) != "8" {
		t.Error(c)
	}
	r.run(2 * TCalm)
	r.wantKind(ForeignJob, 0)
	r.wantKind(Started, 1)
}

func TestAttemptsAreCapped(t *testing.T) {
	r := newRig(t)
	r.tick()
	for i := range maxAttempts + 1 {
		r.remember("1", Attempt{RecipeID: string(rune('1' + i)), Runs: 1, At: r.clock.now, Lost: true})
		r.trim("1")
	}
	if a := r.unconfirmed["1"]; len(a) != maxAttempts || a[0].RecipeID != "2" {
		t.Errorf("%+v", a)
	}
	r.wantKind(Errors, 1)
}

func TestBusyWithOurJobSettlesTheStart(t *testing.T) {
	ours := job("50", "7", "running", 5, true)
	r := newRig(t, step7(5))
	r.Config.ActionsPerTick = 1
	r.game.on("start_job", lost(nil), answer{raw: gameError("busy", `,"job":`+ours), then: r.put("1", ours)})
	r.tick()
	r.after(TCalm)
	r.next(Tick)
	r.wantCalls("start_job", 2)
	r.wantKind(Started, 1)
	r.game.finish("1")
	r.after(TAct)
	r.wantCalls("collect_output", 1)
	r.wantKind(ForeignJob, 0)
}

func TestBusyWithAnotherJobSettlesNothing(t *testing.T) {
	for _, other := range []string{job("50", "8", "running", 5, true), job("50", "7", "completing", 5, true), job("50", "7", "running", 5, false)} {
		r := newRig(t, step7(5))
		r.Config.ActionsPerTick = 1
		r.game.on("start_job", lost(nil), answer{raw: gameError("busy", `,"job":`+other)})
		r.tick()
		r.after(TCalm)
		r.next(Tick)
		r.wantCalls("start_job", 2)
		r.wantKind(Started, 0)
	}
}

func TestStaleAttemptIsNotAdopted(t *testing.T) {
	for name, away := range map[string]func(*rig){
		"idle":     func(r *rig) { r.control.State = StateIdle },
		"excluded": func(r *rig) { r.control.Excluded = map[string]bool{"1": true} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.on("start_job", lost(nil))
			r.tick()
			away(r)
			r.run(DefaultUnconfirmedFor + Tick)
			r.put("1", job("50", "7", "ready", 5, true))()
			r.control = Control{State: StateRunning, Goal: "goal"}
			r.run(5 * Tick)
			r.wantKind(ForeignJob, 1)
			r.wantCalls("collect_output", 0)
		})
	}
}

func TestConfirmationAfterSeveralFreeReadings(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.recipes["7"] = recipe{covered: 5, maxRuns: 5}
	r.game.on("start_job", lost(func() { r.game.recipes["7"] = recipe{covered: 0, maxRuns: 5} }))
	r.tick()
	r.after(TCalm)
	r.run(6 * Tick)
	r.put("1", job("50", "7", "running", 5, true))()
	r.after(Tick)
	r.wantKind(Started, 1)
	r.wantKind(ForeignJob, 0)
}

func TestConfirmedJobWithoutRunsCountsAsAskedFor(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(r.put("1", job("50", "7", "running", 0, true))))
	r.tick()
	left := r.steps[0]
	r.after(TCalm - time.Second)
	r.once()
	r.after(time.Second)
	if d := r.wantKind(Started, 1)[0]; d.Runs != 5 || left.left != 0 {
		t.Errorf("%+v, %d left", d, left.left)
	}
}

func TestStartWithoutAJobIDIsUnconfirmed(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", answer{raw: `{"ok":true}`, then: r.put("1", job("50", "7", "running", 5, true))})
	r.tick()
	r.wantKind(StartUnconfirmed, 1)
	r.wantKind(Started, 0)
	r.after(Tick)
	r.wantKind(Started, 1)
}

func TestAJobInTheModuleEndsItsAttempts(t *testing.T) {
	for name, c := range map[string]struct {
		job     string
		foreign int
	}{
		"foreign": {job("50", "8", "running", 1, true), 1},
		"ours":    {job("50", "7", "running", 5, true), 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.on("start_job", lost(r.put("1", c.job)))
			r.tick()
			r.after(TCalm)
			if len(r.unconfirmed) != 0 {
				t.Errorf("%+v", r.unconfirmed)
			}
			r.put("1", job("51", "7", "running", 5, true))()
			r.after(Tick)
			// The later job is of the pilot, whatever became of the first.
			if n := len(r.kinds(Started)) + c.foreign; n != 1 {
				t.Errorf("%+v", r.feed)
			}
		})
	}
}

func TestForeignJobRequestsAPlan(t *testing.T) {
	r := newRig(t)
	r.tick()
	r.run(replanSoon)
	r.put("1", job("50", "8", "running", 1, true))()
	r.after(Tick)
	if r.planner.calls != 2 {
		t.Errorf("%d plans", r.planner.calls)
	}
}

func TestJobWithoutAnIDIsNotOurs(t *testing.T) {
	r := newRig(t, step7(5))
	r.put("1", `{"recipe":"R7","recipe_id":7,"state":"ready","runs":5.0,"started_by_you":true}`)()
	r.Config.AdoptRunning = true
	r.tick()
	r.after(TAct)
	r.wantCalls("collect_output", 0)
	r.wantKind(ForeignJob, 1)
}

func TestLaterJobInAModuleOfOursIsNotOurs(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.put("1", job("777", "7", "ready", 5, true))()
	r.after(TAct)
	r.wantCalls("collect_output", 0)
	r.wantKind(ForeignJob, 1)
}

func TestCollectOfAJobThatIsNotOurs(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	r.game.on("collect_output", answer{raw: gameError("not_yours", "")}, answer{raw: gameError("not_yours", "")})
	r.run(TReplan)
	r.wantCalls("collect_output", 1)
	r.wantKind(ForeignJob, 1)
}

func TestInputIsCheckedAgainWhenTheCargoChanges(t *testing.T) {
	r := newRig(t, step7(1), on("2", 1), recipe8(1))
	r.Config.GoneAfter = 1
	r.game.add("2")
	r.game.recipes["8"] = recipe{covered: 0, maxRuns: 5}
	r.tick()
	r.after(TAct)
	if n := len(r.game.all("list_recipes")); n != 2 {
		t.Errorf("%d checks around a start", n)
	}
	check8 := func() (n int) {
		for _, c := range r.game.all("list_recipes") {
			if string(c.args["recipe_id"]) == "8" {
				n++
			}
		}
		return n
	}
	r.game.finish("1")
	r.after(TAct)
	r.after(TAct)
	if n := check8(); n != 1 {
		t.Fatalf("%d checks after a collect", n)
	}
	r.planner.plan.Steps = []Step{recipe8(1)}
	r.game.module("2").job = "" // Vanished: its materials are back in the cargo.
	r.after(TAct)
	if n := check8(); n != 2 {
		t.Errorf("%d checks after a vanished job", n)
	}
}

func TestInputIsCheckedAgainAfterACollect(t *testing.T) {
	r := newRig(t, on("2", 1), recipe8(1))
	r.game.add("2")
	r.game.recipes["8"] = recipe{covered: 0, maxRuns: 5}
	r.tick()
	r.after(TAct)
	checks := len(r.game.all("list_recipes"))
	r.game.finish("2")
	r.game.recipes["8"] = recipe{covered: 5, maxRuns: 5}
	r.after(TAct)
	r.after(TAct)
	if n := len(r.game.all("list_recipes")); n != checks+1 {
		t.Errorf("%d more checks", n-checks)
	}
	r.wantCalls("start_job", 2)
}

func TestRecipesReplyIsReadByID(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("list_recipes", answer{raw: `{"recipes":[{"recipe_id":8,"max_runs":9,"runs_covered":9},{"recipe_id":7,"max_runs":3,"runs_covered":3}]}`})
	r.tick()
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["runs"]) != "3" {
		t.Error(c)
	}
}

func TestJobWithoutAnIDSettlesNoAttempt(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(r.put("1", `{"recipe":"R7","recipe_id":7,"state":"ready","runs":5.0,"started_by_you":true}`)))
	r.tick()
	r.run(3 * TCalm)
	r.wantKind(Started, 0)
	r.wantKind(ForeignJob, 1)
}

func TestForeignJobInAnExcludedModuleIsNotReported(t *testing.T) {
	r := newRig(t)
	r.tick()
	r.control.Excluded = map[string]bool{"1": true}
	r.put("1", job("50", "8", "running", 1, true))()
	r.run(TReplan)
	r.wantKind(ForeignJob, 0)
}

func TestLostStartNeedsReadingsOfItsModule(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	modules := r.game.modules
	r.game.on("start_job", lost(func() { r.game.modules = modules[1:] }))
	r.tick()
	r.planner.plan.Steps = []Step{on("2", 5)}
	r.next(TCalm) // The plan is made while the module is away.
	r.game.modules = modules
	for range DefaultGoneAfter - 1 {
		r.next(Tick)
		r.wantCalls("start_job", 1)
	}
	r.next(Tick)
	r.wantCalls("start_job", 2)
}

// A refusal is just what makes the pilot act by hand.
func TestJobAfterARefusedStartIsForeign(t *testing.T) {
	for _, state := range []string{"running", "ready"} {
		r := newRig(t, step7(5))
		r.game.on("start_job", answer{raw: gameError("offline", "")})
		r.tick()
		r.wantKind(RefusedStart, 1)
		r.planner.plan.Steps = nil
		r.put("1", job("555", "7", state, 5, true))()
		r.after(TCalm)
		r.game.finish("1")
		r.run(TReplan)
		r.wantKind(ForeignJob, 1)
		r.wantKind(Started, 0)
		r.wantCalls("collect_output", 0)
		if s := r.Snapshot(); s.StartedRuns["7"] != 0 || s.Own["1"] != "" {
			t.Errorf("%+v", s)
		}
	}
}

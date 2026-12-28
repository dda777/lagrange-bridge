package engine

import (
	"fmt"
	"testing"
	"time"
)

// waitingFor has n recipes without input in module "1", from recipe 100 on.
func waitingFor(t *testing.T, n int) *rig {
	r := newRig(t)
	for i := range n {
		id := fmt.Sprint(100 + i)
		r.game.recipes[id] = recipe{covered: 0, maxRuns: 9}
		r.planner.plan.Steps = append(r.planner.plan.Steps, Step{ModuleID: "1", RecipeID: id, Runs: 1})
	}
	return r
}

// checked returns the recipes looked at since call number from.
func (r *rig) checked(from int) map[string]int {
	got := map[string]int{}
	for _, c := range r.game.calls[from:] {
		if c.command == "list_recipes" {
			got[string(c.args["recipe_id"])]++
		}
	}
	return got
}

func TestChecksPerTickAreBounded(t *testing.T) {
	const recipes, rotation = 60, 15 * Tick // 4 in a tick.
	r := waitingFor(t, recipes)
	r.once()
	for minute := range 10 {
		before := len(r.game.all("list_recipes"))
		for end := r.clock.now.Add(time.Minute); r.clock.now.Before(end); {
			from := len(r.game.calls)
			r.next(Tick)
			n := 0
			for _, k := range r.checked(from) {
				n += k
			}
			if n > DefaultMaxChecksPerTick {
				t.Fatalf("%d checks in a tick", n)
			}
		}
		if n := len(r.game.all("list_recipes")) - before; n > 9*DefaultMaxChecksPerTick {
			t.Errorf("minute %d: %d checks", minute, n)
		}
	}
	from := len(r.game.calls)
	r.run(rotation + 2*Tick) // Two ticks may have asked for a plan.
	if got := r.checked(from); len(got) != recipes {
		t.Errorf("%d of %d recipes looked at in a rotation", len(got), recipes)
	}
	if n := len(r.kinds(WaitingInput)); n < recipes || n > 2*recipes { // Once in 10 min each.
		t.Errorf("%d decisions", n)
	}

	r.game.recipes["137"] = recipe{covered: 9, maxRuns: 9}
	r.run(rotation + 2*Tick)
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["recipe_id"]) != "137" {
		t.Error(c)
	}
}

func TestMaxChecksPerTick(t *testing.T) {
	r := waitingFor(t, 10)
	r.Config.MaxChecksPerTick = 7
	r.once()
	r.next(Tick)
	r.wantCalls("list_recipes", 7)
	r.next(Tick)
	r.wantCalls("list_recipes", 10)
	r.next(Tick) // What was said holds for TRecheck.
	r.wantCalls("list_recipes", 10)
}

// The first checks go in the order of the plan.
func TestFirstStepsAreCheckedFirst(t *testing.T) {
	r := waitingFor(t, 10)
	r.once()
	for tick := range 2 {
		from := len(r.game.calls)
		r.next(Tick)
		got := r.checked(from)
		for i := range 4 {
			if got[fmt.Sprint(100+4*tick+i)] != 1 {
				t.Errorf("tick %d: %v", tick, got)
			}
		}
	}
}

// Many waiting steps in one module take no turn from another.
func TestChecksAreSharedByTheModules(t *testing.T) {
	r := waitingFor(t, 40)
	r.game.add("2")
	r.game.module("2").name = "Assembler"
	r.planner.plan.Steps = append(r.planner.plan.Steps, on("2", 5))
	r.once()
	r.run(12 * Tick)
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["module_id"]) != "2" {
		t.Error(c)
	}
}

// Checks that bring nothing do not keep the others from their turn.
func TestFailingChecksTakeOneTurn(t *testing.T) {
	r := waitingFor(t, 4)
	r.game.add("2")
	r.game.module("2").name = "Assembler"
	r.planner.plan.Steps = append(r.planner.plan.Steps, on("2", 5))
	r.Config.MaxChecksPerTick = 1
	r.once()
	for range 100 {
		r.game.on("list_recipes", answer{raw: `{"recipes":[]}`})
	}
	r.run(4 * Tick)
	r.game.script["list_recipes"] = nil
	r.run(2 * Tick)
	r.wantCalls("start_job", 1)
}

// An old answer that a step could start is no reason to start it.
func TestOldCheckStartsNothing(t *testing.T) {
	r := waitingFor(t, 3)
	r.game.recipes["100"] = recipe{covered: 9, maxRuns: 9}
	r.Config.MaxChecksPerTick = 1
	r.once()
	r.acted = r.clock.now // The check is made, and the start has to wait.
	key := checkKey{"1", "100"}
	if oneAction() {
		key.module = "Printer"
	}
	r.checks[key] = check{name: "Printer", at: r.clock.now.Add(-time.Hour), covered: 9, maxRuns: 9}
	r.checksAsked[key] = r.clock.now
	r.next(TAct)
	r.wantCalls("list_recipes", 1)
	r.wantCalls("start_job", 0)
	r.next(Tick)
	r.next(Tick)
	r.wantCalls("list_recipes", 3)
	r.wantCalls("start_job", 1)
}

// A step that is not looked at anyway takes no turn: its turn would never end.
func TestStepsThatCannotStartTakeNoTurn(t *testing.T) {
	for name, block := range map[string]func(r *rig){
		"not allowed": func(r *rig) { r.control.Excluded = map[string]bool{"1": true} },
		"offline":     func(r *rig) { r.game.module("1").online = false },
		"busy":        func(r *rig) { r.game.module("1").job = job("50", "9", "running", 1, false) },
		"resting":     func(r *rig) { r.memos[stepKey{"1", "7"}] = &memo{rest: r.clock.now.Add(time.Hour)} },
		"held": func(r *rig) {
			r.Config.HoldFor = time.Hour
			r.remember("1", Attempt{RecipeID: "7", Runs: 1, At: r.clock.now, Lost: true})
		},
		"spent": func(r *rig) { r.started["7"] = 1000 },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(1), Step{ModuleID: "2", RecipeID: "8", Runs: 1})
			r.Config.MaxChecksPerTick = 1
			r.game.add("2")
			r.game.module("2").name = "Assembler"
			r.game.recipes["8"] = recipe{covered: 9, maxRuns: 9}
			r.once()
			block(r)
			r.run(4 * Tick)
			if c := r.wantCalls("start_job", 1)[0]; string(c.args["module_id"]) != "2" {
				t.Error(c)
			}
		})
	}
}

func TestUncheckedStepsKeepWaiting(t *testing.T) {
	r := waitingFor(t, 10)
	r.Config.MaxChecksPerTick = 1
	r.once()
	for range 15 {
		r.next(Tick)
	}
	r.asked, r.feed = r.clock.now, nil
	clear(r.alerted)
	r.next(Tick)
	r.wantKind(WaitingInput, 10)
}

// The answer about the only step with input gets old before its next turn.
func TestFreeModuleIsReportedWhileChecksTakeTurns(t *testing.T) {
	r := waitingFor(t, 20)
	r.planner.plan.Steps = append([]Step{step7(5)}, r.planner.plan.Steps...)
	r.Config.MaxChecksPerTick = 1
	r.Writer = &fakeWriter{game: r.game, failing: true} // No start goes through.
	r.once()
	r.run(8 * time.Minute)
	for _, d := range r.kinds(Stuck) {
		if d.Recipe == "R7" {
			return
		}
	}
	t.Errorf("%+v", r.feed)
}

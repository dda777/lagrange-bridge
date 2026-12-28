package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

// shopOf has n free modules, and a plan with a job of recipe 7 for each.
func shopOf(t *testing.T, n int) *rig {
	r := newRig(t)
	r.Config.ActionsPerTick = 0
	r.game.modules = nil
	for i := range n {
		id := fmt.Sprint(i + 1)
		r.game.add(id)
		r.planner.plan.Steps = append(r.planner.plan.Steps, on(id, 5))
	}
	r.once() // It asks for the plan.
	r.game.calls, r.feed = nil, nil
	return r
}

// round ticks as produce.Local does until the engine has nothing more to do at once. Before
// each tick but the first it calls between with the number of ticks so far.
func (r *rig) round(between ...func(ticks int)) {
	r.t.Helper()
	for n := 1; ; n++ {
		if _, err := r.Tick(context.Background()); err != nil && !strings.Contains(err.Error(), "list_industry") {
			r.t.Fatal(err)
		}
		if !r.Eager() {
			return
		}
		if n > 100 {
			r.t.Fatal("no end")
		}
		r.clock.now = r.clock.now.Add(max(0, r.NotBefore().Sub(r.clock.now)))
		for _, f := range between {
			f(n)
		}
	}
}

// done lists the commands and modules of the calls, without the numbers.
func (r *rig) done() string {
	var got []string
	for _, c := range r.game.calls {
		name := map[string]string{"list_industry": "read", "list_recipes": "ask", "start_job": "start", "collect_output": "collect", "list_cargo": "cargo"}[c.command]
		got = append(got, name+string(c.args["module_id"]))
	}
	return strings.Join(got, " ")
}

func (r *rig) wantDone(want string) {
	r.t.Helper()
	if got := r.done(); got != want {
		r.t.Errorf("got  %s\nwant %s", got, want)
	}
}

func (r *rig) finishAll() {
	for _, m := range r.game.modules {
		r.game.finish(m.id)
	}
}

// allReady has all modules hold a finished job of the engine, and forgets what was called.
func (r *rig) allReady() {
	r.t.Helper()
	r.round()
	for _, m := range r.game.modules {
		if m.job == "" {
			r.t.Fatalf("module %s is free", m.id)
		}
	}
	r.finishAll()
	r.budget["7"] = 1000
	for i := range r.steps {
		r.steps[i].left = 5
	}
	r.game.calls, r.feed = nil, nil
	r.clock.now = r.clock.now.Add(Tick)
}

func TestARoundStartsInEveryFreeModule(t *testing.T) {
	r := shopOf(t, 3)
	r.round()
	r.wantDone("read ask1 start1 ask2 start2 ask3 start3")
	calls := r.game.all("start_job")
	for i, c := range calls[1:] {
		if gap := c.at.Sub(calls[i].at); gap != DefaultActionPause {
			t.Error(gap)
		}
	}
}

// One reading does for all collects, and one more for all starts: that after the collects.
func TestARoundCollectsAllAndThenStartsAfterANewReading(t *testing.T) {
	r := shopOf(t, 3)
	r.allReady()
	r.round()
	r.wantDone("read collect1 collect2 collect3 read ask1 start1 ask2 start2 ask3 start3")
}

func TestACollectedModuleIsNotStartedWhileTheReadingShowsItsJob(t *testing.T) {
	r := shopOf(t, 2)
	r.allReady()
	was := r.game.module("1").job
	r.game.on("collect_output", answer{raw: `{"items":[]}`}) // The game says so, and the job stays for now.
	r.round()
	r.wantDone("read collect1 collect2 read")
	r.wantCalls("start_job", 0)
	if r.game.module("1").job != was || !r.replanDue {
		t.Error("the reading that disagrees does not ask for a plan")
	}
}

func TestAReadingWithAJobOfAnotherEndsTheRound(t *testing.T) {
	r := shopOf(t, 3)
	r.game.module("1").job = job("50", "7", "running", 5, false)
	r.onlyReady("2")
	r.round(func(n int) {
		if n == 1 { // After the collect the pilot is faster.
			r.put("3", job("60", "9", "running", 1, true))()
		}
	})
	r.wantDone("read collect2 read")
}

// onlyReady has one module hold a finished job of the engine.
func (r *rig) onlyReady(id string) {
	r.t.Helper()
	r.game.modules, r.steps = slices.Clone(r.game.modules), slices.Clone(r.steps)
	r.round()
	for _, m := range r.game.modules {
		if r.own[m.id] != "" && m.id != id {
			m.job = ""
			delete(r.own, m.id)
			delete(r.jobs, m.id)
			delete(r.seen, m.id)
		}
	}
	r.game.finish(id)
	for i := range r.steps {
		r.steps[i].left = 5
	}
	r.game.calls, r.feed = nil, nil
	r.clock.now = r.clock.now.Add(Tick)
}

// Two steps of different modules want the same ore, and there is enough for one of them.
func TestTwoStepsThatShareAnInputForOneStartOneInARound(t *testing.T) {
	for name, late := range map[string]bool{"the game knows": false, "the game answers from before the start": true} {
		for _, recipes := range [][2]string{{"7", "7"}, {"7", "8"}} {
			t.Run(name+" "+recipes[0]+recipes[1], func(t *testing.T) {
				r := shopOf(t, 2)
				r.game.recipes["8"] = recipe{maxRuns: 50}
				r.steps[1].RecipeID = recipes[1]
				r.budget["8"] = 50
				r.game.hold = &oreHold{have: map[string]int{"500": 60}, shown: map[string]int{"500": 60}, per: 10, late: late, from: map[string]string{"7": "500", "8": "500"}}
				r.steps[0].left, r.steps[1].left = 6, 6
				r.round()
				r.wantCalls("start_job", 1)
				r.wantKind(RefusedStart, 0)
				r.wantKind(WaitingInput, 1)
			})
		}
	}
}

func TestTwoStepsThatShareEnoughInputStartInOneRound(t *testing.T) {
	r := shopOf(t, 2)
	r.game.hold = &oreHold{have: map[string]int{"500": 120}, per: 10, from: map[string]string{"7": "500"}}
	r.round()
	r.wantDone("read ask1 start1 ask2 start2")
}

// The answer for the second one is from before the first start, and holds.
func TestAStepWithAnotherInputIsNotAskedForAgain(t *testing.T) {
	r := shopOf(t, 3)
	r.Config.MaxChecksPerTick = 8
	r.game.recipes["8"], r.game.recipes["9"] = recipe{maxRuns: 50}, recipe{maxRuns: 50}
	r.game.hold = &oreHold{have: map[string]int{"500": 100, "600": 100, "700": 0}, per: 10, from: map[string]string{"7": "500", "8": "600", "9": "700"}}
	r.budget["8"], r.budget["9"] = 50, 50
	// Module 1 has a step without input, which is asked for first.
	r.steps = []*step{{Step: Step{ModuleID: "1", RecipeID: "9", Runs: 5, Name: "x"}, left: 5}, {Step: on("1", 5), left: 5},
		{Step: Step{ModuleID: "2", RecipeID: "9", Runs: 5, Name: "x"}, left: 5}, {Step: Step{ModuleID: "2", RecipeID: "8", Runs: 5, Name: "y"}, left: 5}}
	r.round()
	r.wantDone("read ask1 ask1 start1 ask2 start2")
	if c, ok := r.checks[checkKey{"2", "8"}]; !ok || c.cargoVersion == r.cargoVersion {
		t.Error("what a start took counts as there")
	}
	if c := r.checks[checkKey{"1", "9"}]; c.cargoVersion != r.cargoVersion {
		t.Error("an input that was not there is asked for again after a start")
	}
}

// Of the ore 30 units are to stay. The game does not tell in time that the first job took some.
func TestTheLevelToKeepHoldsForAllStartsOfARound(t *testing.T) {
	r := shopOf(t, 3)
	r.game.hold = &oreHold{have: map[string]int{"500": 90}, shown: map[string]int{"500": 90}, per: 10, late: true, from: map[string]string{"7": "500"}}
	for _, s := range r.steps {
		s.Refine, s.Keep, s.left = true, 30, 4
	}
	r.round()
	r.wantCalls("start_job", 2)
	if left := r.game.hold.have["500"]; left != 30 {
		t.Errorf("%d units are left", left)
	}
}

// Both recipes were asked about before the first start, and that takes what both want.
func TestAnAnswerFromBeforeAStartDoesNotHoldForTheSameStacks(t *testing.T) {
	r := shopOf(t, 2)
	r.game.recipes["8"] = recipe{maxRuns: 50}
	r.budget["8"] = 50
	r.game.hold = &oreHold{have: map[string]int{"500": 60}, per: 10, from: map[string]string{"7": "500", "8": "500"}}
	// Module 1 could start 6 of 8 runs of the one, and takes the other, which is covered in full.
	r.steps = []*step{{Step: Step{ModuleID: "1", RecipeID: "8", Runs: 8, Name: "x"}, left: 8}, {Step: on("1", 6), left: 6},
		{Step: Step{ModuleID: "2", RecipeID: "8", Runs: 5, Name: "x"}, left: 5}}
	r.round()
	r.wantDone("read ask1 ask1 start1 ask2")
}

// The pilot takes ore out right after the first start, which the game has not told of yet: what it
// says is less than the start has left, and still too much.
func TestTheLevelToKeepHoldsIfThePilotTakesSomeOutMeanwhile(t *testing.T) {
	r := shopOf(t, 2)
	r.game.hold = &oreHold{have: map[string]int{"500": 74}, shown: map[string]int{"500": 74}, per: 10, late: true, from: map[string]string{"7": "500"}}
	for _, s := range r.steps {
		s.Refine, s.Keep, s.left = true, 12, 1
	}
	r.round(func(n int) {
		if n == 1 {
			r.game.hold.have["500"] -= 47
			r.game.hold.shown["500"] -= 47
		}
	})
	r.wantCalls("start_job", 1)
}

// The second recipe takes any item with a trait, from the same stacks. How much of that the
// first job took is not known, so nothing that is to leave some of it starts for now.
func TestTheLevelToKeepIsNotRiskedForAnInputUnderAnotherName(t *testing.T) {
	r := shopOf(t, 2)
	r.game.recipes["8"] = recipe{maxRuns: 50}
	r.budget["8"] = 50
	r.game.hold = &oreHold{have: map[string]int{"500": 90}, shown: map[string]int{"500": 90}, per: 10, late: true, trait: "8", from: map[string]string{"7": "500", "8": "500"}}
	r.steps[0].left = 4
	r.steps[1] = &step{Step: Step{ModuleID: "2", RecipeID: "8", Runs: 4, Name: "x", Refine: true, Keep: 30}, left: 4}
	r.round()
	r.wantCalls("start_job", 1)
	r.game.hold.late = false
	r.clock.now = r.clock.now.Add(TAct)
	r.round()
	r.wantCalls("start_job", 2)
	if left := r.game.hold.have["500"]; left != 30 {
		t.Errorf("%d units are left", left)
	}
}

// What the pilot does counts before the next action.
func TestAWordOfThePilotStopsARoundBeforeTheNextAction(t *testing.T) {
	for name, say := range map[string]func(*Control){
		"pause":          func(c *Control) { c.State = StatePaused },
		"stop":           func(c *Control) { c.State = StateIdle },
		"another goal":   func(c *Control) { c.Goal = "other" },
		"no goal":        func(c *Control) { c.Goal = "" },
		"a module less":  func(c *Control) { c.Excluded = map[string]bool{"2": true} },
		"only the first": func(c *Control) { c.Only = []string{"1"} },
	} {
		for _, kind := range []string{"start_job", "collect_output"} {
			t.Run(name+" "+kind, func(t *testing.T) {
				r := shopOf(t, 3)
				if kind == "collect_output" {
					r.allReady()
				}
				r.round(func(n int) {
					if n == 1 {
						say(&r.control)
						r.game.calls = nil
					}
				})
				for _, c := range r.game.actions() {
					// The round is over. A new one may do what the pilot still allows.
					if r.control.State != StateRunning || r.control.Goal == "other" || c.command == "start_job" && r.control.Goal == "" || r.control.bars(string(c.args["module_id"])) {
						t.Error(c)
					}
				}
				if r.game.calls != nil && r.control.State == StateRunning && r.game.calls[0].command != "list_industry" {
					t.Error("no new reading", r.game.calls)
				}
			})
		}
	}
}

// The word comes while the engine asks the game, right before the action.
func TestAPauseDuringTheChecksStopsTheStart(t *testing.T) {
	r := shopOf(t, 3)
	r.game.hold = &oreHold{have: map[string]int{"500": 900}, per: 10, from: map[string]string{"7": "500"}}
	r.round(func(n int) {
		if n == 1 {
			r.game.on("list_recipes", answer{raw: r.game.hold.recipe("7", 50), then: func() { r.control.State = StatePaused }})
		}
	})
	r.wantCalls("start_job", 1)
}

func TestAnythingButAnExecutedActionEndsTheRound(t *testing.T) {
	for name, a := range map[string]answer{
		"no answer":      {err: gp.ErrTimeout},
		"not started":    {err: gp.ErrNotStarted},
		"refused":        {raw: gameError("offline", "")},
		"busy":           {raw: gameError("busy", "")},
		"unknown module": {raw: gameError("unknown_module", "")},
		"no job id":      {raw: `{}`},
		"too many runs":  {raw: gameError("too_many_runs", `,"max_runs":2`)},
	} {
		t.Run("start "+name, func(t *testing.T) {
			r := shopOf(t, 4)
			r.round(func(n int) {
				if n == 1 {
					r.game.on("start_job", a)
				}
			})
			r.wantCalls("start_job", 2)
			if r.Eager() || r.NotBefore().Sub(r.clock.now) < Tick {
				t.Error("the next action follows at once")
			}
		})
	}
	for name, a := range map[string]answer{
		"no answer":     {err: gp.ErrTimeout},
		"refused":       {raw: gameError("offline", "")},
		"nothing there": {raw: gameError("nothing_made", "")},
		"no room":       noRoom(100, 5),
	} {
		t.Run("collect "+name, func(t *testing.T) {
			r := shopOf(t, 4)
			r.allReady()
			r.round(func(n int) {
				if n == 1 {
					r.game.on("collect_output", a)
				}
			})
			r.wantCalls("collect_output", 2)
			r.wantCalls("start_job", 0)
		})
	}
}

func TestAnUnknownStartHoldsItsRecipeAfterTheRound(t *testing.T) {
	r := shopOf(t, 3)
	r.game.on("start_job", answer{err: gp.ErrTimeout})
	r.round()
	r.wantCalls("start_job", 1)
	for range 3 { // 7 s each, and the pause after a loss is 30 s.
		r.clock.now = r.clock.now.Add(Tick)
		r.round()
	}
	r.wantCalls("start_job", 1)
	if !r.held("7", r.clock.now) {
		t.Error("not held")
	}
}

func TestAReadingWithoutAnAnswerEndsTheRound(t *testing.T) {
	r := shopOf(t, 3)
	r.round(func(n int) {
		if n == 1 {
			r.game.on("list_recipes", answer{err: gp.ErrTimeout})
		}
	})
	r.wantCalls("start_job", 1)
	r = shopOf(t, 3)
	r.allReady()
	r.round(func(n int) {
		if n == 3 {
			r.game.on("list_industry", answer{err: gp.ErrTimeout})
		}
	})
	r.wantDone("read collect1 collect2 collect3 read")
}

func TestAModuleTheGameDoesNotKnowIsLeftOutOfTheRound(t *testing.T) {
	r := shopOf(t, 3)
	r.game.recipes["8"] = r.game.recipes["7"]
	r.budget["8"] = 50
	r.steps = append(r.steps, &step{Step: Step{ModuleID: "1", RecipeID: "8", Runs: 5, Name: "x"}, left: 5})
	r.game.on("list_recipes", answer{raw: gameError("unknown_module", "")})
	r.round()
	r.wantDone("read ask1 ask2 start2 ask3 start3")
}

func TestARoundIsBounded(t *testing.T) {
	for _, c := range []struct{ modules, perTick, want int }{{20, 0, 16}, {20, 100, 16}, {5, 3, 3}, {5, 0, 5}} {
		r := shopOf(t, c.modules)
		r.Config.ActionsPerTick = c.perTick
		r.game.recipes["7"] = recipe{covered: 1000, maxRuns: 50}
		r.budget["7"] = 1000
		r.round()
		r.wantCalls("start_job", c.want)
	}
}

// Jobs so short that they are ready at once: each module gets one start and one collect.
func TestAModuleGetsOneActionOfEachKindInARound(t *testing.T) {
	r := shopOf(t, 2)
	for _, s := range r.steps {
		s.left = 500
	}
	r.budget["7"] = 1000
	r.allReady()
	r.round(func(int) { r.finishAll(); r.clock.now = r.clock.now.Add(4 * time.Second) })
	seen := map[string]int{}
	for _, c := range r.game.actions() {
		seen[c.String()]++
		if seen[c.String()] > 1 {
			t.Errorf("%v", c)
		}
	}
}

// Each action takes ten seconds: after 45 there are no more, and a new reading begins the
// next round soon.
func TestARoundEndsAfterItsTime(t *testing.T) {
	r := shopOf(t, 9)
	began := r.clock.now
	r.game.refuse = func(command string, _ map[string]json.RawMessage) string {
		if command == "start_job" {
			r.clock.now = r.clock.now.Add(10 * time.Second)
		}
		return ""
	}
	first := r.round1()
	last := r.game.actions()[len(r.game.actions())-1].at
	if n := len(r.game.actions()); n != 5 || last.Sub(began) >= roundFor+10*time.Second || first == nil {
		t.Errorf("%d actions, the last after %v", n, last.Sub(began))
	}
	if !r.Eager() || r.NotBefore() != r.acted.Add(DefaultActionPause) {
		t.Errorf("the rest waits until %v", r.NotBefore().Sub(r.acted))
	}
	n := len(r.game.all("list_industry"))
	r.clock.now = r.NotBefore()
	r.once()
	if len(r.game.all("list_industry")) != n+1 {
		t.Error("the next one begins without a reading")
	}
}

// round1 ticks until the round that the next tick opens is over.
func (r *rig) round1() (first *round) {
	r.t.Helper()
	for {
		r.once()
		if first == nil {
			first = r.Engine.round
		}
		if r.Engine.round == nil {
			return first
		}
		r.clock.now = r.NotBefore()
	}
}

func TestAnOldReadingIsRenewedWithinARound(t *testing.T) {
	r := shopOf(t, 5)
	r.allReady()
	r.round(func(n int) { r.clock.now = r.clock.now.Add(5 * time.Second) })
	if want := "read collect1 collect2 read collect3 collect4 read collect5 read "; !strings.HasPrefix(r.done(), want) {
		t.Error(r.done())
	}
	for i, c := range r.game.calls {
		if c.command != "start_job" && c.command != "collect_output" {
			continue
		}
		var read time.Time
		for _, b := range r.game.calls[:i] {
			if b.command == "list_industry" {
				read = b.at
			}
		}
		if age := c.at.Sub(read); age > readingFor {
			t.Errorf("%v on a reading that is %v old", c, age)
		}
	}
}

// The readings of a round follow each other quickly: three that lack a job do not prove
// that it is gone.
func TestQuickReadingsDoNotProveThatAJobIsGone(t *testing.T) {
	r := shopOf(t, 1)
	r.round()
	r.game.module("1").job = ""
	r.clock.now = r.clock.now.Add(Tick)
	for range 6 {
		r.once()
		r.clock.now = r.clock.now.Add(time.Second)
	}
	if r.lacking["1"] != 1 {
		t.Errorf("%d readings counted", r.lacking["1"])
	}
	r.next(Tick)
	r.next(Tick)
	if _, known := r.jobs["1"]; known {
		t.Error("still there after three readings that count")
	}
}

// A plan is asked for only once the cargo has had time to show the last action, and the
// round that follows from it begins at once.
func TestThePlanWaitsForTheCargoToSettle(t *testing.T) {
	r := shopOf(t, 1)
	r.round()
	acted := r.acted
	r.asked = time.Time{}
	r.next(2 * time.Second)
	if r.planner.calls != 1 {
		t.Error("asked 2 s after a start")
	}
	r.clock.now = acted.Add(Tick)
	r.once()
	if r.planner.calls != 2 || !r.Eager() {
		t.Errorf("%d plans", r.planner.calls)
	}
}

// Two modules of one name, both free, with work for both: a job of the same ore. The second
// used to wait for its turn behind all other checks, since the first had just asked.
func TestTwoModulesOfOneNameAreBothStarted(t *testing.T) {
	r := shopOf(t, 3)
	r.game.module("3").name = "Assembler"
	r.budget["7"] = 1000
	for i := range 12 { // The third has a lot that waits for input.
		id := fmt.Sprint(100 + i)
		r.game.recipes[id], r.budget[id] = recipe{maxRuns: 5, missing: "Ore"}, 9
		r.steps = append(r.steps, &step{Step: Step{ModuleID: "3", RecipeID: id, Runs: 1, Name: "x"}, left: 1})
	}
	r.steps = slices.Delete(r.steps, 2, 3)
	for _, s := range r.steps[:2] {
		s.left = 500
	}
	for range 5 {
		r.game.calls = nil
		r.round()
		started := map[string]bool{}
		for _, c := range r.game.all("start_job") {
			started[string(c.args["module_id"])] = true
		}
		if !started["1"] || !started["2"] {
			t.Fatalf("started in %v: %s", started, r.done())
		}
		if n := len(r.game.all("list_recipes")); n > DefaultMaxChecksPerTick+2 {
			t.Errorf("%d calls of list_recipes", n)
		}
		for _, m := range r.game.modules {
			r.game.finish(m.id)
		}
		r.clock.now = r.clock.now.Add(Tick)
	}
}

// If the answer for the first holds nothing for a start, the second does not ask again.
func TestTwoModulesOfOneNameShareAnAnswerThatHolds(t *testing.T) {
	r := shopOf(t, 2)
	r.game.recipes["7"] = recipe{covered: 0, maxRuns: 50}
	r.round()
	r.wantDone("read ask1")
	r.wantKind(WaitingInput, 2)
}

func TestAPlanWithNothingLeftForAFreeModuleIsRenewed(t *testing.T) {
	r := shopOf(t, 2)
	r.steps[0].left, r.steps[1].left = 5, 100
	r.game.recipes["7"] = recipe{covered: 1000, maxRuns: 5}
	r.budget["7"] = 1000
	for r.planner.calls < 2 && r.clock.now.Sub(r.made) < TReplan {
		r.finishAll()
		r.clock.now = r.clock.now.Add(Tick)
		r.round()
	}
	if age := r.asked.Sub(time.Unix(1_700_000_000, 0)); age < TIdle || age > TIdle+3*Tick {
		t.Errorf("a new plan after %v", age)
	}
}

func TestEndRoundReadsAgain(t *testing.T) {
	r := shopOf(t, 2)
	r.round(func(n int) {
		if n == 1 {
			r.EndRound()
		}
	})
	r.wantDone("read ask1 start1 read ask2 start2")
}

// The old pace: one action, and 15 s later a reading and the next one.
func TestOneActionPerTickIsThePaceOfOld(t *testing.T) {
	r := shopOf(t, 3)
	r.Config.ActionsPerTick = 1
	r.once()
	if r.Eager() || r.Engine.round != nil || r.NotBefore() != r.clock.now.Add(TAct) {
		t.Errorf("%v", r.NotBefore().Sub(r.clock.now))
	}
	r.next(TAct - time.Second)
	r.next(time.Second)
	r.next(TAct)
	r.wantDone("read ask1 start1 read read ask2 start2 read ask3 start3")
}

func TestTheBudgetHoldsWithinARound(t *testing.T) {
	r := shopOf(t, 4)
	r.budget["7"] = 12
	r.round()
	if n := r.game.runs(); n != 12 {
		t.Errorf("%d runs", n)
	}
	r.wantKind(WaitingPilot, 1)
}

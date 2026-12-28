package engine

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// refine7 takes 10 units of ore for a run.
func refine7(runs, keep int) Step {
	return Step{ModuleID: "1", RecipeID: "7", Runs: runs, Name: "Ore", Refine: true, Keep: keep}
}

// refined is the reply to a start_job that refines, as the game gives it: the first
// product comes in full, the yield of the second one depends on the stacks.
const refined = `{"inputs":[{"consumed":25.0,"draws":[{"holds":44,"item_id":720000000001,"takes":17},{"holds":21,"item_id":720000000002,"takes":8}],"index":0,"item_ids":[720000000001,720000000002],"left_over":40.0,"name":"Ore","share":0.384615,"unit":"units"}],
	"job_id":710000000001,"kind":"refine","max_runs":25,"module_id":1,"outputs":[
	{"changes":[],"index":0,"quantity":29825.0,"type_id":501,"type_name":"Rock","unit":"kg","yield":1.0},
	{"changes":[],"index":1,"quantity":869.8529,"type_id":502,"type_name":"Salt","unit":"kg","yield":0.41421567,"yield_from":["Ore: Salt Fraction"]}],
	"recipe":"Ore","recipe_id":7,"runs":25.0,"seconds":25.0,"skipped_outputs":[],"started":true}`

// The reply of the site's plan routes with refining in it, shared with the tests of the site.
func TestParsePlanRefineGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/engine-plan-refine.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ParsePlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	var got []Step
	for _, s := range plan.Steps {
		if s.Refine {
			s.recipeRaw = nil
			got = append(got, s)
		}
	}
	want := []Step{
		{ModuleID: "700000000003", RecipeID: "14", Runs: 50, Name: "Greenstone", Refine: true, Keep: 10},
		{ModuleID: "700000000001", RecipeID: "298", Runs: 6, Name: "Crude Matter", Refine: true},
		{ModuleID: "700000000002", RecipeID: "298", Runs: 4, Name: "Crude Matter", Refine: true},
	}
	if len(got) != len(want) || len(plan.Steps) <= len(want) {
		t.Fatalf("%+v", plan)
	}
	for i := range want {
		if got[i].ItemIDs != nil || got[i].ModuleID != want[i].ModuleID || got[i].RecipeID != want[i].RecipeID || got[i].Runs != want[i].Runs || got[i].Name != want[i].Name || got[i].Keep != want[i].Keep {
			t.Errorf("%+v, want %+v", got[i], want[i])
		}
	}
}

func TestParsePlanKinds(t *testing.T) {
	plan, err := ParsePlan(json.RawMessage(`{"printOrder":[
		{"kind":"refine","input":{"typeId":5,"leave":2.5},"module":"P #1","item":"Ore","recipeId":7,"runs":2},
		{"kind":"dissolve","module":"P #1","item":"Ore","recipeId":8,"runs":2}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Steps) != 1 || plan.Steps[0].Keep != 3 || plan.Skipped != 1 || !plan.Incomplete {
		t.Errorf("%+v", plan)
	}
}

func TestRefineStartsLikeAPrintWithoutStacks(t *testing.T) {
	r := newRig(t, refine7(40, 0))
	r.game.recipes["7"] = recipe{covered: 65, maxRuns: 25}
	r.game.on("start_job", answer{raw: refined, then: func() { r.game.module("1").job = job("710000000001", "7", "running", 25, true) }})
	r.tick()
	call := r.wantCalls("start_job", 1)[0]
	if got, want := call.String(), `start_job{"module_id":1,"recipe_id":7,"runs":25}`; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	if d := r.wantKind(Started, 1)[0]; d.Runs != 25 || d.RecipeID != "7" {
		t.Errorf("%+v", d)
	}
}

// Until the first reading of the job the planner is told what the game said it will
// make, not the full yield of the recipe.
func TestRefineCountsTheYieldOfTheReply(t *testing.T) {
	r := newRig(t, refine7(25, 0))
	r.game.recipes["7"] = recipe{covered: 25, maxRuns: 25}
	r.game.on("start_job", answer{raw: refined})
	r.tick()
	entry := string(r.jobs["1"].Entry)
	for _, want := range []string{`"quantity":29825`, `"type_id":501`, `"quantity":869.8529`, `"type_id":502`} {
		if !strings.Contains(entry, want) {
			t.Errorf("no %s in %s", want, entry)
		}
	}
}

func TestRefineLeavesWhatIsToStay(t *testing.T) {
	for _, c := range []struct{ covered, keep, want int }{
		{9, 0, 9}, {9, 30, 6}, {9, 31, 5}, {9, 90, 0}, {9, 85, 0}, {9, 500, 0}, {0, 30, 0},
	} {
		r := newRig(t, refine7(20, c.keep))
		r.game.recipes["7"] = recipe{covered: c.covered, maxRuns: 50} // 10 units of ore for each.
		r.tick()
		if got := r.game.runs(); got != c.want {
			t.Errorf("%+v: %d runs", c, got)
		}
		if waits := len(r.kinds(WaitingInput)); (waits > 0) != (c.want == 0) {
			t.Errorf("%+v: %d times waiting", c, waits)
		}
	}
}

// The plan is minutes old, and so may be the last check: the pilot took ore out since.
func TestRefineLooksAgainBeforeItStarts(t *testing.T) {
	r := newRig(t, refine7(4, 30))
	r.game.recipes["7"] = recipe{covered: 7, maxRuns: 50}
	r.acted = r.clock.now // Too early to act: only the plan is made.
	r.tick()
	r.checks[checkKey{"1", "7"}] = check{name: "Printer", at: r.clock.now, cargoVersion: r.cargoVersion, covered: 7, maxRuns: 50, have: 70, perRun: 10}
	r.game.recipes["7"] = recipe{covered: 4, maxRuns: 50}
	r.after(TAct)
	if got := r.game.runs(); got != 1 {
		t.Errorf("%d runs", got)
	}
}

// Without a word of the game on how much there is, nothing is started.
func TestRefineOfUnknownInputWaits(t *testing.T) {
	r := newRig(t, refine7(4, 30))
	reply := `{"recipes":[{"recipe_id":7,"name":"R7","max_runs":5,"runs_covered":9,"inputs_per_run":[]}]}`
	r.game.on("list_recipes", answer{raw: reply}, answer{raw: reply})
	r.tick()
	r.wantCalls("start_job", 0)
}

// A lost start has run, and the plan made after it has seen less ore already: what is
// taken off that plan once more comes back with the next one, soon.
func TestLostRefineIsNotRepeated(t *testing.T) {
	r := newRig(t)
	ore := 100
	use := func(runs int) {
		ore -= 10 * runs
		r.game.recipes["7"] = recipe{covered: ore / 10, maxRuns: 4}
	}
	use(0)
	r.planner.ask = func(json.RawMessage) Plan {
		if ore < 10 {
			return Plan{}
		}
		return Plan{Steps: []Step{refine7(ore/10, 0)}}
	}
	r.game.refuse = func(command string, args map[string]json.RawMessage) string {
		if command == "start_job" {
			use(atoi(args["runs"]))
		}
		return ""
	}
	r.game.on("start_job", answer{err: gpKilled, then: func() { use(4) }})
	r.tick()
	for plans := r.planner.calls; r.planner.calls == plans; { // These readings lack the job.
		r.asked = time.Time{}
		r.next(Tick)
	}
	r.game.module("1").job = job("710000000001", "7", "running", 4, true)
	r.next(Tick)
	if d := r.wantKind(Started, 1)[0]; d.Runs != 4 {
		t.Errorf("%+v", d)
	}
	r.produce(4 * time.Minute)
	if ore != 0 || len(r.kinds(ForeignJob)) != 0 {
		t.Errorf("%d ore left, %+v", ore, r.feed)
	}
}

func TestRefineStaysInTheModuleWhenTheCargoIsFull(t *testing.T) {
	r := newRig(t, refine7(5, 0))
	r.game.recipes["7"] = recipe{covered: 5, maxRuns: 5}
	r.tick()
	r.game.finish("1")
	full := gameError("refused", `,"game_reason":"DigitalChemistryJobError_DestinationFull"`)
	r.game.on("collect_output", answer{raw: full})
	r.after(TAct)
	r.wantKind(CargoFull, 1)
	r.wantKind(Collected, 0)
	r.game.cargo = `{"items":[{"type_id":5,"quantity":1}]}` // Something was moved.
	r.after(TRecheck)
	r.after(Tick)
	r.wantKind(Collected, 1)
	r.wantCalls("start_job", 1)
}

func TestRefineObeysTheRulesOfAPrint(t *testing.T) {
	for name, c := range map[string]Control{
		"excluded": {State: StateRunning, Goal: "goal", Excluded: map[string]bool{"1": true}},
		"only":     {State: StateRunning, Goal: "goal", Only: []string{"2"}},
		"paused":   {State: StatePaused, Goal: "goal"},
		"no goal":  {State: StateRunning},
	} {
		r := newRig(t, refine7(5, 0))
		r.control = c
		r.tick()
		r.run(time.Minute)
		if got := r.game.actions(); slices.ContainsFunc(got, func(c gameCall) bool { return c.command == "start_job" }) {
			t.Errorf("%s: %v", name, got)
		}
	}
	// The budget: the plan wants the same runs again and again.
	r := newRig(t, refine7(4, 0))
	r.game.recipes["7"] = recipe{covered: 1000, maxRuns: 1}
	r.produce(2 * time.Hour)
	if got := r.game.runs(); got != 7 { // 4 * 1.5 + 1
		t.Errorf("%d runs", got)
	}
}

// Printing lacks materials for as long as the queue lasts, so no plan is complete. The
// budget of the refining ends all the same, the pilot is told, and Continue helps.
func TestRefineBudgetIsAnnouncedWhenThePlanIsIncomplete(t *testing.T) {
	r := newRig(t, refine7(4, 0))
	r.planner.plan.Incomplete, r.planner.plan.Missing = true, []string{"Water"}
	r.game.recipes["7"] = recipe{covered: 1000, maxRuns: 1}
	r.produce(time.Hour)
	if got := r.game.runs(); got != 7 { // 4 * 1.5 + 1
		t.Fatalf("%d runs", got)
	}
	if d := r.wantKind(WaitingPilot, 1)[0]; d.Reason != ReasonBudget || d.RecipeID != "7" {
		t.Errorf("%+v", d)
	}
	r.control.Resume++
	r.produce(time.Hour)
	if got := r.game.runs(); got != 14 {
		t.Errorf("%d runs after Continue", got)
	}
	r.wantKind(WaitingOver, 1)
	r.wantKind(WaitingPilot, 2)
}

// A step that waits needs no answer of this very tick: only a start does.
func TestWaitingRefineAsksNoMoreThanAPrint(t *testing.T) {
	calls := func(keep int) int {
		r := newRig(t, refine7(4, keep))
		r.game.recipes["7"] = recipe{covered: 0, maxRuns: 5}
		r.run(5 * time.Minute)
		return len(r.game.all("list_recipes"))
	}
	if got, want := calls(30), calls(0); got > want {
		t.Errorf("%d calls, a step that keeps nothing makes %d", got, want)
	}
}

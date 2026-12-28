package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

// The first start of Antenna on 2026-12-28 named four stacks, and the game refused
// it. The same start without them went through.
func TestRefusedStacksAreTriedWithoutAtOnce(t *testing.T) {
	r := newRig(t, step7(1, "1000004085966", "1000004279893", "1000004085975", "1000004088518"), Step{ModuleID: "2", RecipeID: "7", Runs: 1})
	r.game.add("2")
	r.game.on("start_job", answer{raw: gameError("not_an_input", "")})
	r.tick()
	r.next(TAct)
	c := r.wantCalls("start_job", 2)
	// No other module comes between the two.
	if string(c[1].args["module_id"]) != "1" || c[1].args["item_ids"] != nil || c[1].at.Sub(c[0].at) != TAct {
		t.Error(c)
	}
	r.wantKind(RefusedStart, 1)
	if d := r.wantKind(Started, 1)[0]; d.RecipeID != "7" || d.Runs != 1 {
		t.Errorf("%+v", d)
	}
}

// The refused start spends nothing and leaves nothing to look for.
func TestRefusedStacksCountAsOneStart(t *testing.T) {
	r := newRig(t, step7(5, "31"))
	r.game.on("start_job", answer{raw: gameError("not_an_input", "")})
	r.tick()
	if s := r.Snapshot(); len(s.Unconfirmed) != 0 || len(s.StartedRuns) != 0 || r.failures["start_job"] != 0 {
		t.Errorf("%+v %v", s, r.failures)
	}
	r.next(TAct)
	s := r.Snapshot()
	if s.StartedRuns["7"] != 5 || len(s.Unconfirmed) != 0 || r.failures["start_job"] != 0 || len(r.steps) != 1 || r.steps[0].left != 0 {
		t.Errorf("%+v %v", s, r.failures)
	}
}

// Refused without stacks too: from then on it rests like any refused start.
func TestStartWithoutStacksIsRefusedToo(t *testing.T) {
	r := newRig(t, step7(5, "31"))
	bad := answer{raw: gameError("not_an_input", "")}
	r.game.on("start_job", bad, bad)
	r.tick()
	r.next(TAct)
	r.wantCalls("start_job", 2)
	r.run(TRecheck - 2*Tick)
	r.wantCalls("start_job", 2)
	r.run(3 * Tick)
	r.wantCalls("start_job", 3)
	if r.failures["start_job"] != 0 {
		t.Error("the third one went through")
	}
}

func TestOtherRefusalsRest(t *testing.T) {
	for _, reason := range []string{"offline", "missing_input", "refused", "no_run"} {
		r := newRig(t, step7(5, "31"))
		r.game.on("start_job", answer{raw: gameError(reason, "")})
		r.tick()
		r.run(TRecheck - Tick)
		r.wantCalls("start_job", 1)
	}
}

// No answer: the start may have been executed, whatever came with the error.
func TestUnknownOutcomeIsNotTriedWithoutStacks(t *testing.T) {
	for _, err := range []error{gp.ErrTimeout, gp.ErrOutcomeUnknown} {
		for _, raw := range []string{"", gameError("not_an_input", "")} {
			r := newRig(t, step7(5, "31"))
			r.Config.HoldFor = DefaultUnconfirmedFor
			r.game.on("start_job", answer{raw: raw, err: err})
			r.tick()
			r.run(DefaultUnconfirmedFor - Tick)
			r.wantCalls("start_job", 1)
			r.wantKind(StartUnconfirmed, 1)
			if r.noStacks["7"] {
				t.Error("the stacks count as refused")
			}
		}
	}
}

func TestOnlyARefusalSaysTheStacksAreWrong(t *testing.T) {
	for o := executed; o <= deferred; o++ {
		r := result{outcome: o, reason: "not_an_input"}
		if r.wrongStacks(true) != (o == refused) || r.wrongStacks(false) {
			t.Error(o)
		}
	}
	if (result{outcome: refused, reason: "missing_input"}).wrongStacks(true) {
		t.Error("another reason")
	}
}

func named(c gameCall) bool { return c.args["item_ids"] != nil }

// Live, each of four starts of a goal was refused with its stacks first.
func TestRefusedStacksAreRememberedForTheGoal(t *testing.T) {
	r := newRig(t, step7(1, "31"), Step{ModuleID: "2", RecipeID: "7", Runs: 1, ItemIDs: []string{"32"}}, Step{ModuleID: "2", RecipeID: "8", Runs: 1, ItemIDs: []string{"33"}})
	r.game.add("2")
	r.game.recipes["8"] = recipe{covered: 9, maxRuns: 9}
	r.game.refuse = func(command string, args map[string]json.RawMessage) string {
		if command == "start_job" && args["item_ids"] != nil && string(args["recipe_id"]) == "7" {
			return "not_an_input"
		}
		return ""
	}
	r.produce(10 * time.Minute) // With new plans in between, which name the stacks again.
	calls := r.game.all("start_job")
	if len(calls) < 6 {
		t.Fatal(calls)
	}
	for i, c := range calls {
		if seven := string(c.args["recipe_id"]) == "7"; named(c) != (!seven || i == 0) {
			t.Errorf("start %d: %s", i, c)
		}
	}
	// A new goal, or a new run of the program, tries them again.
	n := len(calls)
	r.control.Goal = "another"
	r.produce(TAct)
	if c := r.game.all("start_job")[n:]; len(c) == 0 || !named(c[0]) {
		t.Error(c)
	}
	saved, _ := json.Marshal(r.Snapshot())
	if strings.Contains(strings.ToLower(string(saved)), "stacks") {
		t.Error("the memory is saved")
	}
}

// Whether a start is made does not depend on it: the same runs, budget and pace.
func TestMemoryOfStacksOnlyChangesHowAStartIsSent(t *testing.T) {
	sent := func(known bool) (got []string) {
		r := newRig(t, step7(60, "31"))
		r.once()
		r.noStacks["7"] = known
		r.produce(5 * time.Minute)
		for _, c := range r.game.all("start_job") {
			got = append(got, fmt.Sprint(c.at.Unix(), string(c.args["runs"])))
		}
		return append(got, fmt.Sprint(r.Snapshot().StartedRuns))
	}
	if a, b := fmt.Sprint(sent(false)), fmt.Sprint(sent(true)); a != b {
		t.Errorf("%s\n%s", a, b)
	}
}

// The game lists the stacks it would take for a recipe. One the planner has picked by
// its type alone, and that is not among them, is not named: nothing is refused. Live it
// was 67 t of Olivine for "any item carrying: Radome", which that lot had lost.
func TestOnlyStacksTheGameListsAreNamed(t *testing.T) {
	inputs := func(list string) string {
		return `{"recipes":[{"recipe_id":7,"name":"Antenna","max_runs":5,"runs_covered":5,"inputs_per_run":[` + list + `]}]}`
	}
	wiring, radome := `{"name":"Signal Wiring","per_run":4,"you_have":90,"stacks":[{"item_id":31},{"item_id":"9223372036854775001"}]}`, `{"name":"Any item carrying: Radome","per_run":151,"you_have":900,"stacks":[{"item_id":41}]}`
	for name, c := range map[string]struct {
		reply string
		ids   []string
		named bool
	}{
		"all listed":           {inputs(wiring + "," + radome), []string{"31", "9223372036854775001", "41"}, true},
		"one is not":           {inputs(wiring + "," + radome), []string{"31", "42"}, false},
		"nothing qualifies":    {inputs(wiring + `,{"name":"Radome","per_run":151,"you_have":0,"stacks":[]}`), []string{"31", "41"}, false},
		"no list for an input": {inputs(wiring + `,{"name":"Radome","per_run":151,"you_have":900}`), []string{"31", "42"}, true},
	} {
		r := newRig(t, step7(5, c.ids...))
		r.game.on("list_recipes", answer{raw: c.reply})
		r.tick()
		if got := r.wantCalls("start_job", 1)[0]; named(got) != c.named {
			t.Errorf("%s: %s", name, got)
		}
		r.wantKind(Started, 1)
	}
}

// haltedPlanner is a site on which production was switched off a moment ago.
type haltedPlanner struct{ calls int }

func (p *haltedPlanner) Plan(context.Context, json.RawMessage, json.RawMessage) (Plan, error) {
	p.calls++
	return Plan{}, fmt.Errorf("asked: %w", ErrHalted)
}

func TestBeingSwitchedOffIsNoFailure(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.feed = nil
	p := &haltedPlanner{}
	r.Planner, r.replanDue = p, true
	r.run(2 * replanSoon)
	if p.calls == 0 || len(r.kinds(Errors)) != 0 {
		t.Errorf("%d plans, %+v", p.calls, r.feed)
	}
	r.Planner = &slowPlanner{clock: r.clock, err: errDown}
	r.run(2 * replanSoon)
	r.wantKind(Errors, 1)
}

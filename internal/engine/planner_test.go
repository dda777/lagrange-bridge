package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// slowPlanner answers after d.
type slowPlanner struct {
	clock *fakeClock
	d     time.Duration
	plan  Plan
	err   error
	calls int
}

func (p *slowPlanner) Plan(context.Context, json.RawMessage, json.RawMessage) (Plan, error) {
	p.calls++
	p.clock.now = p.clock.now.Add(p.d)
	return p.plan, p.err
}

func TestSlowFailingPlannerDoesNotStopCollecting(t *testing.T) {
	for _, d := range []time.Duration{5 * time.Second, 25 * time.Second, time.Minute} {
		r := newRig(t, step7(5))
		r.tick()
		r.game.finish("1")
		p := &slowPlanner{clock: r.clock, d: d, err: errDown}
		r.Planner = p
		r.replanDue = true
		r.next(TReplan)
		for range 10 {
			r.next(Tick)
		}
		if p.calls == 0 || len(r.game.all("collect_output")) != 1 {
			t.Errorf("%v: %d plans, %d collects", d, p.calls, len(r.game.all("collect_output")))
		}
	}
}

func TestPlanIsAsOldAsItsQuestion(t *testing.T) {
	r := newRig(t)
	began := r.clock.now
	r.Planner = &slowPlanner{clock: r.clock, d: time.Minute, plan: Plan{Steps: []Step{step7(5)}}}
	r.once()
	if !r.made.Equal(began) {
		t.Errorf("made %v after the question", r.made.Sub(began))
	}
}

// The plans that another module keeps asking for bring the bad stacks back.
func TestBadStacksAreNotTriedForever(t *testing.T) {
	r := newRig(t, step7(5, "31"), Step{ModuleID: "2", RecipeID: "8", Runs: 1})
	r.game.add("2")
	r.game.recipes["8"] = recipe{covered: 9, maxRuns: 9}
	r.game.refuse = func(command string, args map[string]json.RawMessage) string {
		if command != "start_job" {
			return ""
		}
		if string(args["recipe_id"]) == "8" {
			return "offline"
		}
		if _, ok := args["item_ids"]; ok {
			return "not_an_input"
		}
		return ""
	}
	r.run(3 * time.Hour)
	with, without := 0, 0
	for _, c := range r.game.all("start_job") {
		if string(c.args["recipe_id"]) != "7" {
			continue
		}
		if _, ok := c.args["item_ids"]; ok {
			with++
		} else {
			without++
		}
	}
	if with > 2 || without == 0 {
		t.Errorf("%d starts with the bad stacks, %d without", with, without)
	}
}

func TestLostStartWithoutStacksKeepsThemOut(t *testing.T) {
	r := newRig(t, step7(5, "31"))
	r.game.on("start_job", answer{raw: gameError("not_an_input", "")}, lost(nil))
	r.tick()
	r.run(TRecheck + 10*Tick)
	calls := r.wantCalls("start_job", 3)
	for _, c := range calls[1:] {
		if _, ok := c.args["item_ids"]; ok {
			t.Error(c)
		}
	}
}

func TestConfirmedStartWithoutStacksLetsAPlanNameThem(t *testing.T) {
	r := newRig(t, step7(80, "31"))
	r.game.on("start_job", answer{raw: gameError("not_an_input", "")}, lost(r.put("1", job("50", "7", "running", 50, true))))
	r.tick()
	r.run(TRecheck + TCalm + 3*Tick)
	r.game.finish("1")
	r.run(TReplan)
	if c := r.wantCalls("start_job", 3)[2]; string(c.args["item_ids"]) != "[31]" {
		t.Error(c)
	}
}

func TestSecondRefusalOfStacksKeepsThemOutAgain(t *testing.T) {
	r := newRig(t, step7(200, "31"))
	bad := answer{raw: gameError("not_an_input", "")}
	r.game.on("start_job", bad)
	r.tick()
	r.run(TRecheck + 2*Tick)
	r.wantCalls("start_job", 2)
	r.run(replanSoon + Tick) // The plan names the stacks again.
	r.game.on("start_job", bad)
	r.game.finish("1")
	r.run(5 * Tick)
	r.wantCalls("start_job", 3)
	r.asked = time.Time{}
	r.run(TRecheck + 2*Tick)
	for i, c := range r.wantCalls("start_job", 4) {
		if _, ok := c.args["item_ids"]; ok != (i%2 == 0) {
			t.Errorf("start %d: %s", i, c)
		}
	}
}

package engine

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// stockRig has a goal of 10 runs. stock is what the cargo of the ship holds.
func stockRig(t *testing.T) (r *rig, stock *int) {
	r, stock = newRig(t), new(int)
	r.planner.ask = func(industry json.RawMessage) Plan {
		runs, free := jobsIn(industry)
		if runs+*stock >= 10 || len(free) == 0 {
			return Plan{}
		}
		return Plan{Steps: []Step{{ModuleID: free[0], RecipeID: "7", Runs: 10 - runs - *stock}}}
	}
	return r, stock
}

// boarded has made the goal in one ship. Then the pilot boards another.
func boarded(t *testing.T) (r *rig, stock *int, old []*facility) {
	r, stock = stockRig(t)
	r.tick()
	r.game.finish("1")
	r.after(TAct)
	r.wantCalls("collect_output", 1)
	*stock = 10
	r.after(Tick)
	old = r.game.modules
	r.game.modules = []*facility{{id: "11", name: "Printer", online: true}, {id: "12", name: "Printer", online: true}}
	*stock = 0
	return r, stock, old
}

func (r *rig) otherShip() (got []Decision) {
	for _, d := range r.kinds(Stuck) {
		if strings.Contains(d.Text, "another ship") {
			got = append(got, d)
		}
	}
	return got
}

func TestAnotherShipIsNotHome(t *testing.T) {
	r, _, _ := boarded(t)
	r.stacked = time.Time{} // It would be time to stack.
	plans, actions := r.planner.calls, len(r.game.actions())
	for end := r.clock.now.Add(50 * time.Minute); r.clock.now.Before(end); {
		if r.next(Tick) {
			t.Fatal("done in another ship")
		}
	}
	if n := len(r.game.actions()); n != actions {
		t.Errorf("acted in another ship: %v", r.game.actions()[actions:])
	}
	if r.planner.calls != plans {
		t.Error("planned for another ship")
	}
	if n := len(r.otherShip()); n != 5 {
		t.Errorf("told %d times in 50 min", n)
	}
	if s := r.Snapshot(); !s.Away || !slices.Equal(s.Modules, []string{"1"}) {
		t.Errorf("%v %v", s.Away, s.Modules)
	}
}

func TestWorkGoesOnInAnotherShip(t *testing.T) {
	for name, c := range map[string]struct {
		step   func(r *rig)
		runs   int
		before func(r *rig) // Instead of a look at the ship.
	}{
		"resume":                         {step: func(r *rig) { r.control.Resume++ }, runs: 16},
		"goal":                           {step: func(r *rig) { r.control.Goal = "new" }, runs: 20},
		"resume while the bridge is off": {step: func(r *rig) { r.restart(); r.control.Resume++ }, runs: 16},
		"no goal":                        {step: func(r *rig) { r.control.Goal = "" }, runs: 10},
		"restart":                        {step: func(r *rig) { r.restart() }, runs: 10},
		"pause":                          {step: func(r *rig) { r.control.State = StatePaused; r.after(Tick); r.control.State = StateRunning }, runs: 10},
		"resume before it was seen":      {step: func(*rig) {}, runs: 10, before: func(r *rig) { r.control.Resume++ }},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, _ := boarded(t)
			if c.before != nil {
				c.before(r)
			}
			r.run(time.Minute)
			if c.before == nil && !r.Snapshot().Away {
				t.Fatal("at home")
			}
			c.step(r)
			r.run(time.Minute)
			if n := r.game.runs(); n != c.runs {
				t.Errorf("%d runs, want %d", n, c.runs)
			}
			if s := r.Snapshot(); s.Away == (c.runs != 10) || slices.Contains(s.Modules, "11") != (c.runs != 10) {
				t.Errorf("%v %v", s.Away, s.Modules)
			}
		})
	}
}

func TestOldModulesComeBack(t *testing.T) {
	r, stock, old := boarded(t)
	r.run(time.Minute)
	r.game.modules, *stock = append(r.game.modules, old...), 5
	r.game.module("11").online, r.game.module("12").online = false, false
	r.game.module("1").online = false
	r.run(time.Minute)
	if s := r.Snapshot(); s.Away || !slices.Equal(s.Modules, []string{"1", "11", "12"}) {
		t.Errorf("%v %v", s.Away, s.Modules)
	}
	r.game.module("1").online = true
	*stock = 10
	r.run(TReplan)
	if !r.after(Tick) {
		t.Error("not done at home")
	}
}

// A resume names the ship the pilot was told about, not the next one.
func TestResumeIsForTheShipSeen(t *testing.T) {
	r, stock, old := boarded(t)
	r.run(time.Minute)
	r.control.Resume++
	r.game.modules = []*facility{{id: "21", name: "Printer", online: true}}
	r.run(time.Minute)
	if len(r.game.all("start_job")) != 1 || !r.Snapshot().Away {
		t.Errorf("%v", r.game.actions())
	}

	// Back at home the same resume does no harm.
	r, stock, old = boarded(t)
	r.run(time.Minute)
	r.control.Resume++
	r.game.modules, *stock = old, 10
	r.run(time.Minute)
	if s := r.Snapshot(); s.Away || !slices.Equal(s.Modules, []string{"1"}) {
		t.Errorf("%v %v", s.Away, s.Modules)
	}
	r.game.modules = []*facility{{id: "11", name: "Printer", online: true}}
	r.run(time.Minute)
	if !r.Snapshot().Away {
		t.Error("the resume was kept")
	}
}

// Between two ships the game may list nothing.
func TestNoModulesBetweenTwoShips(t *testing.T) {
	r, _, _ := boarded(t)
	next := r.game.modules
	r.game.modules = nil
	r.run(3 * Tick)
	if n := len(r.otherShip()); n != 0 {
		t.Errorf("%d decisions about another ship without a module", n)
	}
	if len(r.kinds(Stuck)) != 1 {
		t.Errorf("%+v", r.kinds(Stuck))
	}
	r.control.Resume++
	r.run(3 * Tick)
	r.game.modules = next
	r.run(time.Minute)
	r.wantCalls("start_job", 1)
	if len(r.otherShip()) != 1 {
		t.Errorf("%+v", r.feed)
	}
}

func TestModulesChangeOneByOne(t *testing.T) {
	r := newRig(t)
	r.game.add("2")
	r.after(Tick)
	for _, id := range []string{"3", "4", "5"} {
		r.game.add(id)
		r.game.modules = r.game.modules[1:]
		r.after(Tick)
	}
	if s := r.Snapshot(); s.Away || !slices.Equal(s.Modules, []string{"4", "5"}) || len(r.otherShip()) != 0 {
		t.Errorf("%v %v", s.Away, s.Modules)
	}
}

func TestSetOfModulesIsSavedOnChangeOnly(t *testing.T) {
	r := newRig(t)
	r.game.add("2")
	saves := 0
	r.Config.Persist = func(State) error { saves++; return nil }
	r.run(5 * Tick)
	n := saves
	slices.Reverse(r.game.modules)
	r.run(5 * Tick)
	if saves != n {
		t.Errorf("%d saves for the same modules", saves-n)
	}
}

func TestJobsOfAnotherShipAreNotAdopted(t *testing.T) {
	r, _, _ := boarded(t)
	r.Config.AdoptRunning = true
	r.game.modules[0].job = job("777", "7", "ready", 1, true)
	r.restart()
	r.run(time.Minute)
	r.control.Resume++
	r.run(time.Minute)
	r.wantCalls("collect_output", 1)
	if r.Snapshot().Own["11"] != "" {
		t.Error("adopted")
	}
}

// The pilot goes on in the new ship and comes back later: our job there is ours,
// and waits for the pilot's word like everything in a place that is not home.
func TestOurJobInTheShipTheWorkHasLeft(t *testing.T) {
	r, stock := stockRig(t)
	r.tick()
	old := r.game.modules
	r.game.modules = []*facility{{id: "11", name: "Printer", online: true}}
	r.run(time.Minute)
	r.control.Resume++
	r.run(time.Minute)
	r.game.modules, *stock = old, 0
	r.game.finish("1")
	r.run(time.Minute)
	r.wantCalls("collect_output", 0)
	r.wantKind(ForeignJob, 0)
	r.control.Resume++
	r.run(time.Minute)
	r.wantCalls("collect_output", 1)
}

// The plan was made before the pilot left.
func TestBackHomeAPlanComesFirst(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.module("1").online = false
	r.tick()
	old := r.game.modules
	r.game.modules = []*facility{{id: "11", name: "Printer", online: true}}
	r.next(Tick)
	r.game.modules = old
	r.game.module("1").online = true
	r.planner.err = errDown
	r.run(time.Minute)
	r.wantCalls("start_job", 0)
	r.planner.err = nil
	r.run(time.Minute)
	r.wantCalls("start_job", 1)
}

func TestResumeForNoModulesIsForNoShip(t *testing.T) {
	r, _, _ := boarded(t)
	next := r.game.modules
	r.game.modules = nil
	r.run(3 * Tick)
	r.control.Resume++
	r.game.modules = next
	r.run(time.Minute)
	r.wantCalls("start_job", 1)
	if !r.Snapshot().Away {
		t.Error("at home in a ship the pilot was not asked about")
	}
}

// The resume came while the bridge was off, before it knew of the new ship.
func TestResumeBeforeTheShipWasSeenAfterARestart(t *testing.T) {
	r, _, _ := boarded(t)
	r.restart()
	r.control.Resume++
	r.run(time.Minute)
	r.wantCalls("start_job", 1)
	if !r.Snapshot().Away {
		t.Error("at home")
	}
}

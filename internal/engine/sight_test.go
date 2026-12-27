package engine

import (
	"strings"
	"testing"
	"time"
)

// lostOutOfSight has a lost start in module "1", which is not listed since.
// Module "2" is free and planned for the same work.
func lostOutOfSight(t *testing.T, then string) (r *rig, all []*facility) {
	r = newRig(t, step7(5))
	r.game.add("2")
	all = r.game.modules
	r.game.on("start_job", lost(func() {
		all[0].job = then
		r.game.modules = all[1:]
	}))
	r.tick()
	r.wantCalls("start_job", 1)
	r.goalOf5()
	return r, all
}

// givenUp returns the decisions that end a window.
func (r *rig) givenUp() (got []Decision) {
	for _, d := range r.kinds(Stuck) {
		if strings.Contains(d.Text, "did not come back") {
			got = append(got, d)
		}
	}
	return got
}

func TestLostStartOutOfSightHoldsItsRecipe(t *testing.T) {
	r, _ := lostOutOfSight(t, "")
	r.run(29 * time.Minute)
	r.wantCalls("start_job", 1)
	if r.after(Tick) || len(r.givenUp()) != 0 {
		t.Errorf("done, or given up: %+v", r.feed)
	}
	r.run(5 * time.Minute)
	if c := r.wantCalls("start_job", 2)[1]; string(c.args["module_id"]) != "2" {
		t.Error(c)
	}
	if d := r.givenUp(); len(d) != 1 || d[0].ModuleID != "1" || d[0].Recipe != "R7" || d[0].Runs != 5 {
		t.Errorf("%+v", d)
	}
	r.run(time.Hour)
	if len(r.givenUp()) != 1 || len(r.Snapshot().MissingSince) != 0 {
		t.Errorf("%+v", r.Snapshot())
	}
}

func TestLostStartIsSettledWhenItsModuleComesBack(t *testing.T) {
	ours := job("50", "7", "ready", 5, true)
	for name, c := range map[string]struct {
		job              string
		idle, restart    bool
		started, foreign int
	}{
		"our job":                 {job: ours, started: 1},
		"our job after a pause":   {job: ours, idle: true, started: 1},
		"our job after a restart": {job: ours, restart: true, started: 1},
		"another job":             {job: job("50", "8", "ready", 5, true), foreign: 1},
		"of another pilot":        {job: job("50", "7", "ready", 5, false), foreign: 1},
		"free":                    {},
	} {
		t.Run(name, func(t *testing.T) {
			r, all := lostOutOfSight(t, c.job)
			r.run(10 * time.Minute)
			if c.idle {
				r.control.State = StateIdle
				r.run(5 * time.Minute)
			}
			if c.restart {
				r.restart()
			}
			r.wantCalls("start_job", 1)
			r.game.modules, r.control.State = all, StateRunning
			r.after(Tick)
			r.wantKind(Started, c.started)
			r.wantKind(ForeignJob, c.foreign)
			if s := r.Snapshot(); len(s.Unconfirmed) != 0 || len(s.MissingSince) != 0 {
				t.Errorf("%+v", s)
			}
			r.run(TReplan)
			r.wantCalls("collect_output", c.started)
			if c.job == "" { // Nothing had happened: the work is still to be done.
				r.wantCalls("start_job", 2)
			}
			if len(r.givenUp()) != 0 {
				t.Errorf("%+v", r.givenUp())
			}
		})
	}
}

// The start may have been executed after the readings that showed a free module.
func TestFreeReadingsBeforeTheModuleVanishedProveNothing(t *testing.T) {
	r := newRig(t, step7(5))
	r.Config.HoldFor = DefaultUnconfirmedFor
	r.game.add("2")
	all := r.game.modules
	r.game.on("start_job", lost(nil))
	r.tick()
	r.planner.plan.Steps = []Step{on("2", 5)}
	r.run(TCalm + 3*Tick)
	r.game.modules = all[1:]
	r.run(20 * time.Minute)
	r.wantCalls("start_job", 1)
}

func TestRefusedStartHasNoWindow(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.game.on("start_job", answer{raw: gameError("offline", "")})
	r.tick()
	r.game.modules = r.game.modules[1:]
	r.run(DefaultUnconfirmedFor + 2*Tick)
	if s := r.Snapshot(); len(r.unconfirmed) != 0 || len(s.MissingSince) != 0 {
		t.Errorf("%+v %+v", r.unconfirmed, s)
	}
	r.run(time.Hour)
	if len(r.givenUp()) != 0 {
		t.Errorf("%+v", r.feed)
	}
}

// longReady has a job of ours in module "1" that has been ready for an hour. The
// module is not listed from the next reading on.
func longReady(t *testing.T) (r *rig, all []*facility) {
	r = newRig(t, step7(5))
	r.game.add("2")
	r.tick()
	r.game.finish("1")
	r.control.Excluded = map[string]bool{"1": true}
	r.run(time.Hour)
	r.control.Excluded = nil
	r.goalOf5()
	all = r.game.modules
	r.game.modules = all[1:]
	return r, all
}

func TestLongReadyJobHasItsWindow(t *testing.T) {
	r, all := longReady(t)
	r.after(Tick)
	if s := r.Snapshot(); s.Own["1"] == "" || !s.MissingSince["1"].Equal(r.clock.now) || len(r.givenUp()) != 0 {
		t.Fatalf("one reading without the module: %+v", s)
	}
	since := r.clock.now
	r.run(10 * time.Minute)
	if s := r.Snapshot(); !s.MissingSince["1"].Equal(since) {
		t.Errorf("the window has moved to %v", s.MissingSince)
	}
	r.game.modules = all
	r.run(5 * Tick)
	r.wantCalls("collect_output", 1)
	r.wantCalls("start_job", 1)
	if s := r.Snapshot(); len(s.MissingSince) != 0 {
		t.Errorf("%+v", s.MissingSince)
	}
}

// Each absence has a window of its own, and a restart does not renew it.
func TestWindowOutOfSight(t *testing.T) {
	r, all := longReady(t)
	r.Config.OutOfSightFor = time.Hour
	r.control.State = StatePaused // Reads only: the job stays in the module.
	r.run(50 * time.Minute)
	r.game.modules = all
	r.after(Tick)
	r.game.modules = all[1:]
	r.run(50 * time.Minute)
	r.restart()
	r.Config.OutOfSightFor = time.Hour
	r.run(5 * time.Minute)
	if len(r.givenUp()) != 0 {
		t.Errorf("%+v", r.givenUp())
	}
	r.run(6 * time.Minute)
	if len(r.givenUp()) != 1 || r.Snapshot().Own["1"] != "" {
		t.Errorf("%+v", r.feed)
	}
}

func TestUnknownModuleOnCollectMeansOutOfSight(t *testing.T) {
	for _, back := range []bool{true, false} {
		r := newRig(t, step7(5))
		r.game.add("2")
		all := r.game.modules
		r.tick()
		r.game.finish("1")
		r.goalOf5()
		r.game.on("collect_output", answer{raw: gameError("unknown_module", ""), then: func() { r.game.modules = all[1:] }})
		r.after(TAct)
		at := r.clock.now
		r.wantCalls("collect_output", 1)
		r.wantKind(ForeignJob, 0)
		if s := r.Snapshot(); s.Own["1"] == "" || !s.MissingSince["1"].Equal(at) {
			t.Fatalf("%+v", s)
		}
		if d := r.wantKind(Stuck, 1)[0]; d.ModuleID != "1" || !strings.Contains(d.Text, "no longer listed") {
			t.Errorf("%+v", d)
		}
		r.run(20 * time.Minute)
		r.wantCalls("collect_output", 1)
		r.wantCalls("start_job", 1)
		if back {
			r.game.modules = all
			r.run(5 * Tick)
			r.wantCalls("collect_output", 2)
			r.wantKind(Collected, 1)
			continue
		}
		r.run(12 * time.Minute)
		if len(r.givenUp()) != 1 || len(r.game.all("start_job")) != 2 {
			t.Errorf("%+v", r.feed)
		}
	}
}

// The game lists the module and does not know it: the job stays ours, the calls
// are few and the pilot is told.
func TestUnknownModuleThatStaysListed(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	for range 100 {
		r.game.on("collect_output", answer{raw: gameError("unknown_module", "")})
	}
	r.run(30 * time.Minute)
	if n := len(r.game.all("collect_output")); n < 10 || n > 31 {
		t.Errorf("%d calls in 30 min", n)
	}
	if r.Snapshot().Own["1"] == "" || len(r.kinds(Stuck)) < 2 {
		t.Errorf("%+v", r.feed)
	}
}

// An earlier start in the module is lost, then another one finds it gone.
func TestUnknownModuleOnStart(t *testing.T) {
	r := newRig(t, step7(5), recipe8(1))
	r.game.add("2")
	r.game.recipes["8"] = recipe{covered: 5, maxRuns: 5}
	all := r.game.modules
	r.game.on("start_job", lost(nil), answer{raw: gameError("unknown_module", ""), then: func() { r.game.modules = all[1:] }})
	r.tick()
	r.after(TCalm)
	r.wantCalls("start_job", 2)
	if s := r.Snapshot(); !s.MissingSince["1"].Equal(r.clock.now) {
		t.Fatalf("%+v", s)
	}
	r.planner.plan.Steps = []Step{on("2", 5)}
	r.run(20 * time.Minute)
	r.wantCalls("start_job", 2)
	r.wantKind(ForeignJob, 0)
}

func TestUnknownModuleOnTheCheckOfARecipe(t *testing.T) {
	r := newRig(t, step7(5), recipe8(1), on("2", 1))
	r.game.add("2")
	r.game.recipes["8"] = recipe{covered: 5, maxRuns: 5}
	r.game.on("list_recipes", answer{raw: gameError("unknown_module", ""), then: func() { r.game.modules = r.game.modules[1:] }})
	r.tick()
	r.run(2 * TAct)
	for i, c := range r.game.all("list_recipes") {
		if i > 0 && string(c.args["module_id"]) == "1" {
			t.Error(c)
		}
	}
	if d := r.kinds(DroppedStep); len(d) == 0 || strings.Contains(d[0].Text, "no such recipe") {
		t.Errorf("%+v", d)
	}
	r.wantCalls("start_job", 1)
}

func TestClockSetBackKeepsTheWindowOfALostStart(t *testing.T) {
	r, _ := lostOutOfSight(t, "")
	r.run(time.Minute)
	r.clock.now = r.clock.now.Add(-24 * time.Hour)
	r.run(29 * time.Minute)
	r.wantCalls("start_job", 1)
	r.run(5 * time.Minute)
	r.wantCalls("start_job", 2)
}

func TestWindowIsNoShorterThanTheHold(t *testing.T) {
	r, _ := lostOutOfSight(t, "")
	r.Config.OutOfSightFor = time.Second
	r.run(DefaultUnconfirmedFor - 2*Tick)
	r.wantCalls("start_job", 1)
}

func TestUnknownModuleOnTheCheckOfARecipeBeginsTheWindow(t *testing.T) {
	r := newRig(t, step7(5), recipe8(1))
	r.game.recipes["8"] = recipe{covered: 5, maxRuns: 5}
	r.game.on("start_job", lost(nil))
	r.tick()
	r.game.on("list_recipes", answer{raw: gameError("unknown_module", "")})
	r.after(TCalm)
	if s := r.Snapshot(); !s.MissingSince["1"].Equal(r.clock.now) {
		t.Errorf("%+v", s.MissingSince)
	}
}

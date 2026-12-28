package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

// restart gives the rig a new engine with the state of the old one, stored as
// a caller would store it.
func (r *rig) restart() {
	r.t.Helper()
	raw, err := json.Marshal(r.Snapshot())
	if err != nil {
		r.t.Fatal(err)
	}
	var s State
	if err := json.Unmarshal(raw, &s); err != nil {
		r.t.Fatal(err)
	}
	r.Engine = r.reborn()
	r.Restore(s)
}

// reborn returns a new engine with nothing but the settings of the old one.
func (r *rig) reborn() *Engine {
	old := r.Engine
	return &Engine{GP: old.GP, Planner: old.Planner, Clock: old.Clock, Emit: old.Emit, Control: old.Control, Config: old.Config}
}

func TestOwnJobSurvivesARestart(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.planner.plan.Steps = nil
	r.restart()
	r.after(TAct)
	r.wantKind(ForeignJob, 0)
	r.game.finish("1")
	r.after(TAct)
	r.wantCalls("collect_output", 1)
	r.run(TReplan)
	if !r.after(Tick) {
		t.Error("never done")
	}
}

func TestAttemptSurvivesARestart(t *testing.T) {
	for name, c := range map[string]struct {
		age time.Duration
		job string
		own bool
	}{
		"in time":     {23 * time.Hour, job("50", "7", "running", 5, true), true},
		"too old":     {25 * time.Hour, job("50", "7", "running", 5, true), false},
		"other pilot": {time.Hour, job("50", "7", "running", 5, false), false},
		"more runs":   {time.Hour, job("50", "7", "running", 6, true), false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.on("start_job", lost(r.put("1", c.job)))
			r.tick()
			r.clock.now = r.clock.now.Add(c.age)
			r.restart()
			r.tick()
			if own := len(r.kinds(Started)) == 1; own != c.own || len(r.kinds(ForeignJob)) != 1-len(r.kinds(Started)) {
				t.Errorf("%+v", r.feed)
			}
			if c.own && r.Snapshot().StartedRuns["7"] != 5 {
				t.Errorf("%+v", r.Snapshot())
			}
		})
	}
}

func TestLongAttemptAgeIsForTheFirstReadingsOnly(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(nil))
	r.tick()
	r.clock.now = r.clock.now.Add(time.Hour)
	r.restart()
	r.planner.plan.Steps = nil
	for range DefaultGoneAfter {
		r.next(Tick)
	}
	r.put("1", job("50", "7", "running", 5, true))()
	r.after(Tick)
	r.wantKind(ForeignJob, 1)
}

func TestFirstTickAfterARestartOnlyPlans(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.module("1").online = false
	r.tick()
	r.game.module("1").online = true
	r.restart()
	r.clock.now = r.clock.now.Add(TAct)
	plans := r.planner.calls
	r.once()
	if r.planner.calls != plans+1 || len(r.game.actions()) != 0 {
		t.Error(r.game.calls)
	}
}

func TestStateIsSavedBeforeAStart(t *testing.T) {
	r := newRig(t, step7(5, "31"))
	var saved []State
	r.Config.Persist = func(s State) error { saved = append(saved, s); return nil }
	atCall := -1
	r.game.on("start_job", answer{err: gp.ErrTimeout, then: func() { atCall = len(saved) }})
	r.tick()
	if atCall < 1 {
		t.Fatal("nothing saved before the start")
	}
	s := saved[atCall-1]
	if a := s.Unconfirmed["1"]; len(a) != 1 || a[0].RecipeID != "7" || a[0].Runs != 5 || !a[0].WithItems || s.Version != StateVersion || !s.Acted.Equal(r.clock.now) {
		t.Errorf("%+v", s)
	}
	if last := saved[len(saved)-1]; last.LostInRow["start_job"] != 1 || last.Calm != TCalm {
		t.Errorf("%+v", last)
	}
	r.control.State = StatePaused
	r.after(TCalm)
	r.run(DefaultGoneAfter * Tick)
	if !saved[len(saved)-1].Unconfirmed["1"][0].Brief {
		t.Error("a restart would forget that the engine was paused")
	}
	n := len(saved)
	r.next(Tick)
	if len(saved) != n {
		t.Error("saved without a change")
	}
	r.game.on("start_job", answer{err: gp.ErrNotStarted})
	r.control.State = StateRunning
	r.run(DefaultUnconfirmedFor)
	if last := saved[len(saved)-1]; last.Own["1"] == "" || len(last.Unconfirmed) != 0 || last.StartedRuns["7"] != 5 {
		t.Errorf("%+v", last)
	}
}

func TestNoStartWithoutASavedState(t *testing.T) {
	r := newRig(t, step7(5))
	fail := error(errDown)
	r.Config.Persist = func(State) error { return fail }
	r.tick()
	r.run(TRecheck)
	r.wantCalls("start_job", 0)
	r.wantKind(Errors, 1)
	if len(r.unconfirmed) != 0 {
		t.Errorf("%+v", r.unconfirmed)
	}
	fail = nil
	r.after(Tick)
	r.wantCalls("start_job", 1)
}

func TestSnapshotIsACopy(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	want := r.Snapshot()
	s := r.Snapshot()
	s.Own["1"], s.StartedRuns["7"], s.Budget["7"] = "x", 99, 99
	if !reflect.DeepEqual(r.Snapshot(), want) {
		t.Error("the engine shares its maps")
	}
	r.Restore(want)
	want.Own["1"] = "y"
	if r.own["1"] == "y" {
		t.Error("the engine keeps the maps it was given")
	}
}

func TestRestoreRefusesAnotherVersion(t *testing.T) {
	r := newRig(t)
	r.Restore(State{Version: StateVersion + 1, Own: map[string]string{"1": "50"}})
	r.wantKind(Errors, 1)
	if len(r.own) != 0 {
		t.Error("read a state of another version")
	}
	r.Restore(State{})
	r.wantKind(Errors, 1)
}

func TestRestoredPaceHolds(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(nil), lost(nil), lost(nil))
	r.tick()
	r.run(5 * time.Minute)
	r.wantCalls("start_job", 3)
	if s := r.Snapshot(); s.LostInRow["start_job"] != 3 || !s.StoppedUntil["start_job"].After(r.clock.now) {
		t.Errorf("%+v", s)
	}
	r.restart()
	r.run(4 * time.Minute)
	r.wantCalls("start_job", 3)
}

func TestGoalChangeKeepsOwnJobs(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.control.Goal = "new"
	r.planner.plan.Steps = nil
	r.after(Tick)
	if s := r.Snapshot(); s.Own["1"] == "" || len(s.StartedRuns) != 0 || len(s.Budget) != 0 || s.Goal != "new" {
		t.Errorf("%+v", s)
	}
}

func TestStateIsSavedWhenCancelled(t *testing.T) {
	r := newRig(t, step7(5))
	var last State
	r.Config.Persist = func(s State) error { last = s; return nil }
	ctx, cancel := context.WithCancel(context.Background())
	r.game.on("start_job", answer{err: context.Canceled, then: cancel})
	r.once()
	_, _ = r.Tick(ctx)
	if len(last.Unconfirmed["1"]) != 1 || len(last.LostInRow) != 0 {
		t.Errorf("%+v", last)
	}
}

func TestLongAttemptAgeDoesNotOutlastTheFirstReading(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.put("1", "")()
	r.restart()
	r.game.on("start_job", lost(nil))
	r.run(replanSoon + 2*Tick)
	r.wantKind(StartUnconfirmed, 1)
	r.control.State = StateIdle
	r.after(time.Hour)
	r.put("1", job("50", "7", "running", 1, true))()
	r.control.State = StateRunning
	r.after(Tick)
	r.wantKind(ForeignJob, 1)
}

func TestRestoredTimesInTheFutureDoNotFreezeTheEngine(t *testing.T) {
	r := newRig(t, step7(5))
	later := r.clock.now.Add(100 * time.Hour)
	r.Restore(State{Version: StateVersion, Acted: later, Stacked: later, CalmUntil: later, StoppedUntil: map[string]time.Time{"start_job": later}})
	r.run(DefaultLostActionsPause + 3*Tick)
	r.wantCalls("start_job", 1)
}

func TestNotDoneWhileAnOwnJobIsOutOfSight(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.tick()
	r.game.modules = r.game.modules[1:]
	r.planner.plan.Steps = nil
	r.run(2 * TReplan)
	if r.after(Tick) {
		t.Error("done")
	}
}

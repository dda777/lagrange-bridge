package engine

import (
	"context"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

// outage loses every reading for d.
func (r *rig) outage(d time.Duration) {
	r.t.Helper()
	for range 100 {
		r.game.on("list_industry", lost(nil))
	}
	for end := r.clock.now.Add(d); r.clock.now.Before(end); {
		r.clock.now = r.clock.now.Add(Tick)
		_, _ = r.Tick(context.Background())
	}
	r.game.script["list_industry"] = nil
}

func TestOurJobIsRecognizedAfterAnOutage(t *testing.T) {
	for name, away := range map[string]func(*rig){
		"no readings": func(r *rig) { r.outage(5 * time.Minute) },
		"sleep":       func(r *rig) { r.clock.now = r.clock.now.Add(8 * time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.on("start_job", lost(r.put("1", job("50", "7", "running", 5, true))))
			r.tick()
			r.planner.plan.Steps = nil
			away(r)
			r.game.finish("1")
			r.run(10 * time.Minute)
			r.wantKind(ForeignJob, 0)
			r.wantKind(Started, 1)
			r.wantCalls("collect_output", 1)
		})
	}
}

func TestOutageDoesNotExcuseIdleOrExcluded(t *testing.T) {
	for name, away := range map[string]Control{
		"idle":     {State: StateIdle},
		"excluded": {State: StateRunning, Goal: "goal", Excluded: map[string]bool{"1": true}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.on("start_job", lost(r.put("1", job("50", "7", "running", 5, true))))
			r.tick()
			r.control = away
			r.outage(4 * time.Minute)
			r.control = Control{State: StateRunning, Goal: "goal"}
			r.outage(4 * time.Minute)
			r.run(3 * TCalmMax)
			r.wantKind(Started, 0)
			r.wantKind(ForeignJob, 1)
		})
	}
}

// slept returns t after a sleep of the computer: the wall clock has moved, the
// monotonic one has not. Only the layout of time.Time allows to build that.
func slept(t time.Time, d time.Duration) time.Time {
	(*[2]uint64)(unsafe.Pointer(&t))[0] += uint64(d/time.Second) << 30
	return t
}

func TestSleepIsSeenInSpiteOfTheMonotonicClock(t *testing.T) {
	r := newRig(t, step7(50))
	r.clock.now = time.Now()
	r.stacked = r.clock.now
	r.game.module("1").online = false
	r.tick()
	r.game.module("1").online = true
	before, plans := r.clock.now, r.planner.calls
	r.clock.now = slept(before.Add(Tick), 8*time.Hour)
	if d := r.clock.now.Sub(before); d != Tick {
		t.Fatalf("the layout of time.Time has changed: %v", d)
	}
	if d := r.clock.now.Round(0).Sub(before.Round(0)); d != 8*time.Hour+Tick {
		t.Fatalf("the layout of time.Time has changed: %v", d)
	}
	r.once()
	r.wantCalls("start_job", 0)
	if r.planner.calls != plans+1 {
		t.Errorf("%d plans", r.planner.calls-plans)
	}
}

func TestOutcomeUnknownIsALostStart(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", answer{err: gp.ErrOutcomeUnknown})
	r.tick()
	a := r.unconfirmed["1"]
	if len(a) != 1 || !a[0].Lost || !r.held("7", r.clock.now) || r.lostInRow["start_job"] != 1 {
		t.Errorf("%+v, %v", a, r.lostInRow)
	}

	r = newRig(t, step7(5))
	r.game.on("start_job", answer{err: gp.ErrNotStarted})
	r.tick()
	if len(r.unconfirmed) != 0 || r.held("7", r.clock.now) || len(r.lostInRow) != 0 {
		t.Errorf("%+v, %v", r.unconfirmed, r.lostInRow)
	}
}

func TestHoldFor(t *testing.T) {
	for _, hold := range []time.Duration{0, DefaultUnconfirmedFor, 2 * DefaultUnconfirmedFor} {
		r := newRig(t, step7(5))
		r.Config.HoldFor = hold
		r.game.on("start_job", lost(nil))
		r.tick()
		lostAt := r.clock.now
		r.run(2*DefaultUnconfirmedFor + 5*Tick)
		gap := r.wantCalls("start_job", 2)[1].at.Sub(lostAt)
		if gap < hold || gap > hold+time.Minute {
			t.Errorf("hold %v: started again after %v", hold, gap)
		}
	}
}

func TestRefusalsDoNotPushOutALostStart(t *testing.T) {
	ids := []string{"11", "12", "13", "14", "15"}
	steps := []Step{step7(5)}
	for _, id := range ids {
		steps = append(steps, Step{ModuleID: "1", RecipeID: id, Runs: 1})
	}
	r := newRig(t, steps...)
	r.game.on("start_job", lost(nil))
	for _, id := range ids {
		r.game.recipes[id] = recipe{covered: 9, maxRuns: 9}
		for range 5 {
			r.game.on("start_job", answer{raw: gameError("offline", "")})
		}
	}
	r.tick()
	r.planner.err = errDown
	r.after(TCalm)
	for range 8 { // At the full pace: more refusals than fit into the list.
		r.after(TAct)
	}
	starts := r.game.all("start_job")
	if len(starts) < 6 {
		t.Fatalf("%d starts", len(starts))
	}
	for _, c := range starts[1:] {
		if string(c.args["recipe_id"]) == "7" {
			t.Errorf("the hold was released at %v", c.at.Sub(starts[0].at))
		}
	}
	if a := r.unconfirmed["1"]; len(a) != maxAttempts || !a[0].Lost {
		t.Errorf("%+v", a)
	}
	for _, d := range r.kinds(Errors) {
		if strings.Contains(d.Text, "forgotten") {
			t.Errorf("%+v", d)
		}
	}
}

func TestPendingStartPushesOutNoLostOne(t *testing.T) {
	r := newRig(t, step7(5))
	r.once()
	for _, id := range []string{"21", "22", "23", "24"} {
		r.remember("1", Attempt{RecipeID: id, Runs: 1, At: r.clock.now, Lost: true})
	}
	r.game.on("start_job", answer{raw: gameError("offline", "")})
	r.once()
	a := r.unconfirmed["1"]
	if r.wantCalls("start_job", 1); len(a) != maxAttempts || a[0].RecipeID != "21" {
		t.Errorf("%+v", a)
	}
}

func TestJobStartedByHandAfterARefusalIsForeignAfterARestart(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", answer{raw: gameError("offline", "")})
	r.tick()
	if s := r.Snapshot(); len(s.Unconfirmed) != 0 {
		t.Errorf("%+v", s.Unconfirmed)
	}
	r.restart()
	r.clock.now = r.clock.now.Add(20 * time.Hour)
	r.put("1", job("555", "7", "ready", 3, true))()
	r.run(time.Minute)
	r.wantKind(ForeignJob, 1)
	r.wantCalls("collect_output", 0)

	// A state that holds one all the same.
	r = newRig(t)
	r.Restore(State{Version: StateVersion, Unconfirmed: map[string][]Attempt{"1": {{RecipeID: "7", Runs: 5, At: r.clock.now}}}})
	r.put("1", job("555", "7", "ready", 3, true))()
	r.run(time.Minute)
	r.wantCalls("collect_output", 0)
}

func TestRefusedAttemptGetsNoLongWindowAfterAnOutage(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", answer{raw: gameError("offline", "")})
	r.tick()
	r.put("1", job("555", "7", "ready", 3, true))()
	r.outage(6 * time.Minute)
	r.run(3 * TCalmMax)
	r.wantKind(ForeignJob, 1)
}

func TestBusyWithOurKnownJobIsNotCountedTwice(t *testing.T) {
	r := newRig(t, step7(10))
	r.Config.GoneAfter = 1
	r.game.recipes["7"] = recipe{covered: 100, maxRuns: 5}
	r.tick()
	known := r.game.module("1").job
	r.after(Tick)
	r.unconfirmed["1"] = []Attempt{{RecipeID: "7", Runs: 5, At: r.clock.now.Add(-TCalm), Lost: true, free: 2}}
	r.game.on("list_industry", answer{raw: `{"modules":[{"module_id":1,"name":"Printer","online":true,"job":null}]}`})
	r.game.on("start_job", answer{raw: gameError("busy", `,"job":`+known)})
	r.made = r.clock.now
	r.replanDue = false
	r.next(TAct)
	r.wantCalls("start_job", 2)
	if n := r.Snapshot().StartedRuns["7"]; n != 5 {
		t.Errorf("%d runs counted", n)
	}
	r.wantKind(Started, 1)
}

// A crash during the call leaves the state that was saved before it.
func TestCrashDuringAStart(t *testing.T) {
	for name, executed := range map[string]bool{"executed": true, "not executed": false} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			var saved, atCall State
			r.Config.Persist = func(s State) error { saved = s; return nil }
			r.game.on("start_job", answer{err: gpKilled, then: func() { atCall = saved }})
			r.tick()
			r.Engine = r.reborn()
			r.Restore(atCall)
			if !r.held("7", r.clock.now) {
				t.Error("the recipe is not held")
			}
			if executed {
				r.put("1", job("50", "7", "running", 5, true))()
			}
			r.next(Tick)
			r.next(TAct)
			r.next(Tick)
			if executed {
				r.wantKind(ForeignJob, 0)
				r.wantKind(Started, 1)
			}
			r.wantCalls("start_job", 1+map[bool]int{true: 0, false: 1}[executed])
		})
	}
}

func TestLostStartIsMatchedBeforeARefusedOne(t *testing.T) {
	r := newRig(t)
	r.once()
	r.remember("1", Attempt{RecipeID: "7", Runs: 5, At: r.clock.now})
	r.remember("1", Attempt{RecipeID: "7", Runs: 6, At: r.clock.now, Lost: true})
	r.remember("1", Attempt{RecipeID: "7", Runs: 7, At: r.clock.now})
	if a, ok := r.match("1", "7", 5, DefaultUnconfirmedFor, r.clock.now); !ok || !a.Lost {
		t.Errorf("%+v %v", a, ok)
	}
}

func TestConfirmedStartCountsTheRunsOfTheJob(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(r.put("1", job("50", "7", "running", 3, true))))
	r.tick()
	r.next(TCalm)
	if n := r.Snapshot().StartedRuns["7"]; n != 3 || r.wantKind(Started, 1)[0].Runs != 3 {
		t.Errorf("%d runs", n)
	}
}

func TestBusyWithoutALostStartIsForeign(t *testing.T) {
	hand := job("555", "7", "running", 3, true)
	for _, detail := range []string{`,"job":` + hand, ""} {
		r := newRig(t, step7(5))
		r.game.on("start_job", answer{raw: gameError("busy", detail), then: r.put("1", hand)})
		r.tick()
		r.game.finish("1")
		r.run(time.Minute)
		r.wantKind(ForeignJob, 1)
		r.wantKind(Started, 0)
		r.wantCalls("collect_output", 0)
	}
}

// The attempt is young at the last good reading and too old at the next one,
// although the outage itself is shorter than its limit.
func TestOurJobIsRecognizedAfterAShortOutage(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(nil))
	r.tick()
	r.planner.err = errDown
	r.run(150 * time.Second) // Read as free all this time.
	r.put("1", job("50", "7", "running", 5, true))()
	r.outage(3 * Tick)
	r.run(TCalmMax)
	r.wantKind(ForeignJob, 0)
	r.wantKind(Started, 1)
}

func TestRefusedAttemptDoesNotShortenTheWindowOfALostOne(t *testing.T) {
	r := newRig(t, step7(5), recipe8(1))
	r.game.recipes["8"] = recipe{covered: 9, maxRuns: 5}
	r.game.on("start_job", answer{raw: gameError("offline", "")}, lost(r.put("1", job("50", "8", "running", 1, true))))
	r.tick()
	r.after(TAct)
	r.wantCalls("start_job", 2)
	r.outage(6 * time.Minute)
	r.run(3 * TCalmMax)
	r.wantKind(ForeignJob, 0)
}

// With remote calls a lost start may still run after another job of the module
// has come and gone.
func TestHoldForOutlivesAnotherJobInTheModule(t *testing.T) {
	for name, second := range map[string]answer{
		"started":   {raw: `{"job_id":60,"runs":1}`},
		"confirmed": lost(nil),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5), recipe8(1))
			r.Config.HoldFor = DefaultUnconfirmedFor
			r.game.recipes["8"] = recipe{covered: 9, maxRuns: 5}
			second.then = r.put("1", job("60", "8", "ready", 1, true))
			r.game.on("start_job", lost(nil), second)
			r.tick()
			r.planner.err = errDown // The steps stay.
			r.after(TCalm)
			r.run(TCalm + 5*Tick)
			r.wantCalls("start_job", 2)
			r.wantCalls("collect_output", 1)
			if !r.held("7", r.clock.now) {
				t.Error("the hold has ended")
			}
			r.put("1", job("50", "7", "running", 5, true))()
			r.after(Tick)
			r.wantKind(ForeignJob, 0)
			r.wantKind(Started, 2)
		})
	}
}

func TestHoldForExtendsAShortLimit(t *testing.T) {
	r := newRig(t, step7(5))
	r.Config.UnconfirmedFor, r.Config.HoldFor = time.Minute, 5*time.Minute
	r.game.on("start_job", lost(nil))
	r.tick()
	r.run(4 * time.Minute)
	r.wantCalls("start_job", 1)
	r.put("1", job("50", "7", "running", 5, true))()
	r.after(Tick)
	r.wantKind(Started, 1)
}

func TestIdleAfterARestartKeepsTheLongWindow(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(r.put("1", job("50", "7", "running", 5, true))))
	r.tick()
	r.restart()
	r.control.State = StateIdle
	r.run(time.Hour)
	r.control.State = StateRunning
	r.run(3 * Tick)
	r.wantKind(ForeignJob, 0)
	r.wantKind(Started, 1)
}

func TestEarlierIdlenessDoesNotCount(t *testing.T) {
	r := newRig(t, step7(5))
	r.control = Control{State: StateRunning, Goal: "goal", Excluded: map[string]bool{"1": true}}
	r.once()
	r.control = Control{State: StateIdle}
	r.next(Tick)
	r.control = Control{State: StateRunning, Goal: "goal"}
	r.game.on("start_job", lost(r.put("1", job("50", "7", "running", 5, true))))
	r.after(Tick)
	r.wantCalls("start_job", 1)
	r.outage(5 * time.Minute)
	r.run(2 * TCalmMax)
	r.wantKind(ForeignJob, 0)
}

func TestHoldForKeepsOnlyLostAttempts(t *testing.T) {
	r := newRig(t, step7(5))
	r.Config.HoldFor = DefaultUnconfirmedFor
	r.game.on("start_job", answer{raw: gameError("offline", "")})
	r.tick()
	r.put("1", job("60", "8", "running", 1, true))()
	r.after(Tick)
	if len(r.unconfirmed) != 0 {
		t.Errorf("refused: %+v", r.unconfirmed)
	}

	r = newRig(t, step7(5))
	r.Config.HoldFor = DefaultUnconfirmedFor
	r.game.on("start_job", lost(r.put("1", job("50", "7", "running", 5, true))))
	r.tick()
	r.after(TCalm)
	if len(r.unconfirmed) != 0 {
		t.Errorf("confirmed: %+v", r.unconfirmed)
	}
}

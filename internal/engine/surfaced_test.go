package engine

import (
	"strings"
	"testing"
	"time"
)

func TestSecondExhaustionIsReported(t *testing.T) {
	r := newRig(t, step7(2))
	r.planner.plan.Missing = []string{"Water"}
	r.tick()
	r.produce(time.Hour)
	r.wantKind(BudgetSpent, 1)
	r.planner.plan.Missing = nil
	r.produce(time.Hour)
	r.wantKind(BudgetSpent, 2)
}

func TestReadyJobOutOfReachIsReported(t *testing.T) {
	for name, hide := range map[string]func(*rig){
		"excluded": func(r *rig) { r.control.Excluded = map[string]bool{"1": true} },
		"unlisted": func(r *rig) { r.game.modules = r.game.modules[1:] },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.add("2")
			r.tick()
			r.planner.plan.Steps = nil
			r.after(Tick)
			r.wantKind(Stuck, 0)
			r.game.finish("1")
			r.acted = r.clock.now
			r.once() // Read as ready, too early to collect.
			hide(r)
			r.run(TAlert - 2*Tick)
			if d := r.wantKind(Stuck, 1)[0]; d.ModuleID != "1" || !strings.Contains(d.Text, "ready") {
				t.Errorf("%+v", d)
			}
			r.run(3 * Tick)
			r.wantKind(Stuck, 2)
		})
	}
}

func TestRunningJobOutOfReachIsNotReported(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.after(Tick)
	r.control.Excluded = map[string]bool{"1": true}
	r.run(TAlert)
	r.wantKind(Stuck, 0)
}

func TestFailedSaveAfterAStartSaysWhatHappened(t *testing.T) {
	r := newRig(t, step7(5))
	r.once()
	calls := 0
	r.Config.Persist = func(State) error {
		if calls++; calls > 1 {
			return errDown
		}
		return nil
	}
	r.once()
	r.wantCalls("start_job", 1)
	d := r.wantKind(Errors, 1)[0]
	if strings.Contains(d.Text, "no job is started") || !strings.Contains(d.Text, "tracked") || d.ModuleID != "1" {
		t.Errorf("%+v", d)
	}
}

func TestStackAllDoesNotTakeEveryAction(t *testing.T) {
	r := newRig(t, step7(5))
	r.stacked = time.Time{}
	for range 1000 {
		r.game.on("stack_all", answer{raw: `{"code":"scope_denied"}`})
	}
	r.run(time.Hour)
	r.wantCalls("stack_all", 1)
	r.wantKind(StackRefused, 1)
	if len(r.game.all("start_job")) == 0 {
		t.Error("no start")
	}

	r = newRig(t, step7(5))
	r.stacked = time.Time{}
	for range 1000 {
		r.game.on("stack_all", answer{raw: `{"code":"not_paired"}`})
	}
	r.run(TStack - Tick)
	r.wantCalls("stack_all", 1)
	r.wantCalls("start_job", 1)
}

func TestFailedSaveBeforeAStartIsReported(t *testing.T) {
	r := newRig(t, step7(5))
	r.once()
	r.saved = r.Snapshot() // Nothing but the attempt is new in the next tick.
	r.Config.Persist = func(State) error { return errDown }
	r.once()
	r.wantCalls("start_job", 0)
	if d := r.wantKind(Errors, 1)[0]; !strings.Contains(d.Text, "no job is started") {
		t.Errorf("%+v", d)
	}
}

func TestJobThatEndedOutOfSightIsReported(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.tick()
	r.planner.plan.Steps = nil
	r.after(Tick)
	r.game.modules = r.game.modules[1:]
	r.run(30 * time.Second)
	r.wantKind(Stuck, 0)
	r.run(time.Minute)
	r.wantKind(Stuck, 1)
}

func TestLaterFailedSaveDoesNotNameAnOldStart(t *testing.T) {
	r := newRig(t, step7(5))
	r.Config.Persist = func(State) error { return nil }
	r.tick()
	r.Config.Persist = func(State) error { return errDown }
	r.game.finish("1")
	r.after(TAct)
	if d := r.wantKind(Errors, 1)[0]; strings.Contains(d.Text, "tracked") {
		t.Errorf("%+v", d)
	}
}

func TestForeignReadyJobInAnExcludedModuleIsNotReported(t *testing.T) {
	r := newRig(t)
	r.tick()
	r.control.Excluded = map[string]bool{"1": true}
	r.put("1", job("50", "8", "ready", 1, true))()
	r.run(time.Minute)
	r.wantKind(Stuck, 0)
}

package engine

import (
	"fmt"
	"testing"
)

func TestTimersDoNotRunWhileAJobIsThere(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.recipes["7"] = recipe{covered: 0, maxRuns: 5}
	r.tick()
	r.put("1", job("50", "8", "running", 1, true))()
	r.run(2 * TStuck)
	r.put("1", "")()
	r.run(5 * Tick)
	r.wantKind(Stuck, 0)
}

func TestFreeWithWorkTimerIsResetByAStart(t *testing.T) {
	r := newRig(t, step7(500))
	r.tick()
	r.run(2 * TIdle)
	r.game.finish("1")
	r.run(5 * Tick)
	r.wantKind(Stuck, 0)
	r.wantCalls("start_job", 2)
	if _, ok := r.startable["1"]; ok {
		t.Error("the timer runs on")
	}
}

func TestTimersOfAConfirmedStart(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(r.put("1", job("50", "7", "running", 5, true))))
	r.tick()
	r.after(TCalm)
	if len(r.startable) != 0 || len(r.free) != 0 {
		t.Error("the timers run on")
	}
}

func TestReplannedOnlyWhenTheStepsChange(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.module("1").online = false
	r.tick()
	r.run(4 * TReplan)
	r.wantKind(Replanned, 1)
	r.planner.plan.Steps = []Step{step7(4)}
	r.run(TReplan + Tick)
	r.wantKind(Replanned, 2)
}

func TestRepeatedTroubleIsReportedOnceIn600s(t *testing.T) {
	r := newRig(t, on("99", 1), step7(5))
	for range 30 {
		r.game.on("start_job", answer{raw: gameError("offline", "")})
	}
	r.tick()
	r.run(TAlert - 2*Tick)
	r.wantKind(DroppedStep, 1)
	r.wantKind(RefusedStart, 1)
	r.wantKind(Errors, 1) // start_job keeps failing.
}

func TestForeignJobsOfAModuleAreReportedOnceIn600s(t *testing.T) {
	r := newRig(t)
	r.tick()
	for i := range 20 {
		r.put("1", job(fmt.Sprint(50+i), "8", "running", 1, true))()
		r.after(Tick)
	}
	r.wantKind(ForeignJob, 1)
}

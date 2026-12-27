package engine

import (
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

// A start of 5 runs was lost and not executed. The pilot then starts 3 runs of the
// recipe by hand: the job is his if the engine was kept from working since, or has
// seen that the start came to nothing.
func TestJobByHandAfterALostStartIsForeign(t *testing.T) {
	stop := func(r *rig) {
		r.control.State = StateIdle
		r.next(Tick)
		r.clock.now = r.clock.now.Add(5 * time.Hour)
		r.control.State = StateRunning
	}
	outage := func(r *rig) {
		r.outage(5 * time.Minute)
		r.clock.now = r.clock.now.Add(TCalmMax)
	}
	settled := func(r *rig) {
		r.clock.now = r.clock.now.Add(TCalm)
		for range DefaultGoneAfter {
			r.next(Tick)
		}
	}
	hide := func(r *rig, d time.Duration) {
		all := r.game.modules
		r.game.modules = all[1:]
		r.run(d)
		r.game.modules = all
	}
	for name, before := range map[string]func(*rig){
		"idle": stop,
		"idle, a free reading": func(r *rig) {
			stop(r)
			r.next(Tick)
		},
		"paused, an outage": func(r *rig) {
			r.control.State = StatePaused
			r.next(TCalm)
			outage(r)
			r.control.State = StateRunning
			r.next(Tick)
		},
		"excluded, an outage": func(r *rig) {
			r.control.Excluded = map[string]bool{"1": true}
			outage(r)
			r.next(Tick)
			r.control.Excluded = nil
		},
		"not among the only ones, an outage": func(r *rig) {
			r.control.Only = []string{"2"}
			outage(r)
			r.next(Tick)
			r.control.Only = nil
		},
		"idle, a restart": func(r *rig) {
			stop(r)
			r.restart()
		},
		"idle, a free reading, a restart": func(r *rig) {
			stop(r)
			r.next(Tick)
			r.restart()
		},
		"idle, then out of sight": func(r *rig) {
			stop(r)
			hide(r, Tick)
		},
		"idle while out of sight, then a free reading": func(r *rig) {
			all := r.game.modules
			r.game.modules = all[1:]
			r.next(TCalm)
			r.control.State = StateIdle
			r.next(Tick)
			r.clock.now = r.clock.now.Add(20 * time.Minute)
			r.control.State = StateRunning
			r.game.modules = all
			r.next(Tick)
		},
		"free readings, an outage": func(r *rig) {
			settled(r)
			outage(r)
		},
		"free readings, a long gap": func(r *rig) {
			settled(r)
			r.clock.now = r.clock.now.Add(5 * time.Hour)
		},
		"free readings, a restart": func(r *rig) {
			settled(r)
			r.restart()
			r.clock.now = r.clock.now.Add(5 * time.Hour)
		},
		"free readings, then out of sight": func(r *rig) {
			settled(r)
			hide(r, 5*time.Minute)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.add("2")
			r.game.on("start_job", lost(nil))
			r.tick()
			r.wantCalls("start_job", 1)
			r.planner.plan.Steps = nil
			before(r)
			r.wantPilots()
		})
	}
}

// wantPilots starts a job by hand in module "1" and fails if the engine takes it.
func (r *rig) wantPilots() {
	r.t.Helper()
	r.put("1", job("777", "7", "running", 3, true))()
	r.next(Tick)
	r.game.finish("1")
	r.run(time.Minute)
	r.wantKind(Started, 0)
	r.wantKind(ForeignJob, 1)
	r.wantCalls("collect_output", 0)
	if s := r.Snapshot(); s.StartedRuns["7"] != 0 || s.Own["1"] != "" {
		r.t.Errorf("%+v", s)
	}
}

// Readings go on while the module is excluded. None of them counts before HoldFor
// is over, so the start is still in doubt when the module is allowed again.
func TestJobByHandAfterAnExclusionIsForeign(t *testing.T) {
	for _, allowed := range []bool{false, true} { // At the reading before the job.
		r := newRig(t, step7(5))
		r.Config.HoldFor = DefaultUnconfirmedFor
		r.game.on("start_job", answer{err: gp.ErrOutcomeUnknown})
		r.tick()
		r.planner.plan.Steps = nil
		r.control.Excluded = map[string]bool{"1": true}
		r.run(DefaultUnconfirmedFor + 2*time.Second)
		if allowed {
			r.control.Excluded = nil
		}
		r.next(Tick)
		r.control.Excluded = nil
		r.wantPilots()
	}
}

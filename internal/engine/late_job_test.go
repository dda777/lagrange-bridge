package engine

import (
	"testing"
	"time"
)

// A job started by hand long after a lost start of the same recipe is not ours,
// even if the module went out of sight after the start.
func TestLostStartOutOfSightIsNotOurJobOfDaysLater(t *testing.T) {
	for _, how := range []string{"idle", "off", "sleep"} {
		for name, away := range map[string]time.Duration{"72 h": 72 * time.Hour, "25 h": 25 * time.Hour} {
			t.Run(how+" "+name, func(t *testing.T) {
				r, all := lostOutOfSight(t, "")
				r.run(TCalm + Tick)
				if len(r.Snapshot().MissingSince) == 0 {
					t.Fatal("not missing")
				}
				if how == "idle" {
					r.control.State = StateIdle
					r.next(Tick)
				}
				r.clock.now = r.clock.now.Add(away)
				if how == "off" {
					r.restart()
				}
				r.control.State = StateRunning
				r.game.modules = all
				all[0].job = job("777", "7", "ready", 2, true)
				r.run(2 * time.Minute)
				r.wantCalls("collect_output", 0)
				if own := r.Snapshot().Own["1"]; own != "" {
					t.Errorf("job %s is ours", own)
				}
				r.wantKind(ForeignJob, 1)
			})
		}
	}
}

func TestUnknownModuleThenIdleDoesNotMakeALaterJobOurs(t *testing.T) {
	r := newRig(t, step7(5), recipe8(1))
	r.game.recipes["8"] = recipe{covered: 5, maxRuns: 5}
	r.game.on("start_job", lost(nil))
	r.tick()
	r.game.on("list_recipes", answer{raw: gameError("unknown_module", "")})
	r.after(TCalm)
	if len(r.Snapshot().MissingSince) == 0 {
		t.Fatal("the window has not begun")
	}
	r.control.State = StateIdle
	r.next(Tick)
	r.clock.now = r.clock.now.Add(20 * time.Hour)
	r.control.State = StateRunning
	r.game.modules[0].job = job("777", "7", "ready", 2, true)
	r.run(2 * time.Minute)
	r.wantCalls("collect_output", 0)
	r.wantKind(Started, 0)
	r.wantKind(ForeignJob, 1)
}

// The window of a lost start runs on while the engine is idle, with the time the
// job takes: a job seen before its end is ours, one seen after it is not.
func TestLostStartIsOursUntilItsWindowEnds(t *testing.T) {
	for _, c := range []struct {
		away time.Duration
		ours bool
	}{{149 * time.Minute, true}, {151 * time.Minute, false}} {
		r, all := lostLongStart(t, 2, job("50", "7", "ready", 5, true))
		r.next(TCalm) // The first reading without the module.
		if len(r.Snapshot().MissingSince) == 0 {
			t.Fatal("not missing")
		}
		first := r.clock.now
		r.control.State = StateIdle
		r.next(Tick)
		r.control.State = StateRunning
		r.game.modules = all
		r.clock.now = first.Add(c.away)
		r.once()
		if ours := len(r.kinds(Started)) == 1; ours != c.ours {
			t.Errorf("after %v: ours %v", c.away, ours)
		}
	}
}

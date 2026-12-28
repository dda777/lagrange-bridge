package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A job that is finished by now, or was paused while nobody looked, is lacking in the
// first readings that could show it. That says no more than for a running one.
func TestReadingsWithoutAFinishedJob(t *testing.T) {
	sleep := func(r *rig) { r.clock.now = r.clock.now.Add(2 * time.Hour) }
	for name, gap := range map[string]func(r *rig, m *facility){
		"sleep":   func(r *rig, _ *facility) { sleep(r) },
		"restart": func(r *rig, _ *facility) { sleep(r); r.restart() },
		"idle": func(r *rig, _ *facility) {
			r.control.State = StateIdle
			r.next(Tick)
			sleep(r)
			r.control.State = StateRunning
		},
		"outage": func(r *rig, m *facility) {
			m.job = strings.Replace(m.job, "3600.0", "180.0", 1)
			r.next(Tick)
			r.outage(5 * time.Minute)
		},
		"module away": func(r *rig, _ *facility) {
			all := r.game.modules
			r.game.modules = all[:1]
			r.run(70 * time.Minute)
			r.game.modules = all
		},
		// The job stays where it is, and a plan falls due by chance.
		"no gap": func(r *rig, m *facility) {
			r.control.Excluded = map[string]bool{"2": true} // Else the engine would collect ours.
			r.run(time.Hour)
			r.game.finish("2")
			r.next(Tick)
			r.asked = time.Time{}
		},
	} {
		for _, mine := range []bool{true, false} {
			for _, state := range []string{jobReady, jobPaused} {
				for n := 1; n < DefaultGoneAfter; n++ {
					t.Run(fmt.Sprintf("%s, ours %v, %s, %d readings", name, mine, state, n), func(t *testing.T) {
						r := newRig(t)
						r.game.add("2")
						// The cargo has what was really collected, whatever the decisions say.
						r.planner.ask = func(industry json.RawMessage) Plan {
							runs, free := jobsIn(industry)
							runs += 10 * len(r.game.all("collect_output"))
							if runs >= 10 || len(free) == 0 {
								return Plan{}
							}
							return Plan{Steps: []Step{on(free[len(free)-1], 10-runs)}} // Module "2", if it is free.
						}
						m := r.game.module("2")
						if mine {
							r.tick()
						} else {
							m.job = job("555", "7", "running", 10, true)
						}
						m.job = long(m.job, time.Hour)
						r.run(time.Minute)
						before := r.game.runs()
						gap(r, m)
						r.stacked = r.clock.now
						m.job = strings.NewReplacer(`"running"`, `"`+state+`"`, `"ready"`, `"`+state+`"`).Replace(m.job)
						r.blank(m, n)
						r.run(time.Minute)
						if more := r.game.runs() - before; more != 0 {
							t.Errorf("%d runs more are started for a goal of 10", more)
						}
					})
				}
			}
		}
	}
}

// Readings of the module without the job are not in a row if the module was not
// listed between them.
func TestReadingsWithoutTheModuleBreakTheRow(t *testing.T) {
	r, all := handMade(t, 2*time.Hour)
	real := all[0].job
	for range 3 {
		r.game.modules, all[0].job = all, ""
		r.next(Tick)
		r.asked = time.Time{}
		r.next(Tick)
		r.game.modules = all[1:]
		r.next(Tick)
	}
	r.game.modules, all[0].job = all, real
	r.run(time.Minute)
	r.wantCalls("start_job", 0)
}

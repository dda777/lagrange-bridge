package engine

import (
	"strings"
	"testing"
	"time"
)

// The first readings after a pause of the program may be partial.
func TestNothingIsGivenUpByTheFirstReadingsAfterAGap(t *testing.T) {
	for _, how := range []string{"off", "sleep", "idle", "outage"} {
		for _, what := range []string{"job", "start"} {
			t.Run(how+" "+what, func(t *testing.T) {
				var r *rig
				var all []*facility
				if what == "job" {
					r, all = vanished(t)
					r.after(Tick)
				} else {
					r, all = lostOutOfSight(t, "")
					r.run(time.Minute)
				}
				r.planner.ask = nil
				r.planner.plan.Steps = nil
				if len(r.Snapshot().MissingSince) != 1 {
					t.Fatal("not missing")
				}
				switch how {
				case "off":
					r.restart()
					r.clock.now = r.clock.now.Add(10 * time.Hour)
				case "sleep":
					r.clock.now = r.clock.now.Add(10 * time.Hour)
				case "idle":
					r.control.State = StateIdle
					r.run(time.Hour)
					r.control.State = StateRunning
				case "outage":
					r.outage(time.Hour)
					r.readCalmUntil = time.Time{}
				}
				r.next(Tick)
				r.next(Tick)
				if len(r.givenUp()) != 0 {
					t.Fatalf("given up after two readings: %+v", r.givenUp())
				}
				if what == "job" && how == "off" {
					r.game.modules = all
					r.game.finish("3")
					r.run(TAct + Tick)
					r.wantCalls("collect_output", 1)
					return
				}
				r.next(Tick)
				if len(r.givenUp()) != 1 {
					t.Errorf("%+v", r.feed)
				}
			})
		}
	}
}

func TestGivenUpOneTickBeforeAnyNewStart(t *testing.T) {
	for _, what := range []string{"job", "start"} {
		r, _ := lostOutOfSight(t, "")
		if what == "job" {
			r, _ = vanished(t)
		}
		// The plan has the work already, whatever the engine still counts on.
		r.planner.ask = nil
		r.planner.plan.Steps = []Step{on("2", 5)}
		if what == "job" {
			r.planner.plan.Steps = nil
			r.goalOf5()
		}
		n := len(r.game.all("start_job"))
		for len(r.game.all("start_job")) == n && r.clock.now.Sub(r.feed[0].At) < 2*time.Hour {
			r.next(Tick)
		}
		start := r.wantCalls("start_job", n+1)[n]
		if d := r.givenUp(); len(d) != 1 || start.at.Sub(d[0].At) < Tick {
			t.Errorf("%s: started at %v, given up %+v", what, start.at, d)
		}
	}
}

func TestVanishedJobSaysWhatItBlocks(t *testing.T) {
	r, _ := vanished(t)
	r.run(time.Minute)
	end := r.Snapshot().Jobs["3"].Due.Add(DefaultOutOfSightFor) // A little after the first reading without it.
	d := r.wantKind(Stuck, 1)[0]
	for _, part := range []string{"no longer listed", "goal", "planned again", stamp(end)} {
		if !strings.Contains(d.Text, part) {
			t.Errorf("no %q in %q", part, d.Text)
		}
	}
	// A longer job blocks until its own end and the window after it.
	r, _ = longJob(t, true)
	due := r.Snapshot().Jobs["1"].Due
	r.run(Tick)
	if d := r.wantKind(Stuck, 1)[0]; !strings.Contains(d.Text, stamp(due.Add(DefaultOutOfSightFor))) {
		t.Errorf("%q", d.Text)
	}
}

func TestStampIsInUTC(t *testing.T) {
	at := time.Date(2027, 1, 1, 1, 30, 0, 0, time.FixedZone("Kyiv", 2*3600))
	if got := stamp(at); got != "2026-12-31 23:30 UTC" {
		t.Error(got)
	}
}

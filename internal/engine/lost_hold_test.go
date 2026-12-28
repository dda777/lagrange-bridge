package engine

import (
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

// lostRunning has a start of the whole goal of 10 runs in module "2" that brought
// no answer. Its job runs, and module "1" is free for the same work.
func lostRunning(t *testing.T) (r *rig, m *facility, ours string) {
	r = newRig(t)
	r.game.add("2")
	r.goalOf(10)
	m, ours = r.game.module("2"), job("50", "7", "running", 10, true)
	r.game.on("start_job", lost(r.put("2", ours)))
	r.tick()
	r.wantCalls("start_job", 1)
	return r, m, ours
}

// blank makes n readings that list the module without its job.
func (r *rig) blank(m *facility, n int) {
	r.t.Helper()
	was := m.job
	m.job = ""
	for range n {
		r.next(Tick)
	}
	if m.job != "" {
		r.t.Fatalf("the work is started again: %v", r.game.all("start_job"))
	}
	m.job = was
}

// The first readings that list a module again, or that a new run of the program
// gets, may lack its job. Fewer than GoneAfter of them release nothing.
func TestJobOfALostStartMayBeLackingInAFewReadings(t *testing.T) {
	for name, before := range map[string]func(*rig){
		"in sight": func(r *rig) { r.clock.now = r.clock.now.Add(TCalm) },
		"out of sight": func(r *rig) {
			all := r.game.modules
			r.game.modules = all[:1]
			r.run(5 * time.Minute)
			r.game.modules = all
		},
		"restart": func(r *rig) {
			r.restart()
			r.clock.now = r.clock.now.Add(5 * time.Minute)
		},
		"outage": func(r *rig) {
			r.outage(5 * time.Minute)
			r.clock.now = r.clock.now.Add(TCalmMax)
		},
	} {
		for n := 1; n < DefaultGoneAfter; n++ {
			t.Run(name, func(t *testing.T) {
				r, m, _ := lostRunning(t)
				before(r)
				r.blank(m, n)
				r.run(TReplan)
				r.wantCalls("start_job", 1)
				r.wantKind(Started, 1)
				r.wantKind(ForeignJob, 0)
				r.game.finish("2")
				r.run(2 * Tick)
				r.wantCalls("collect_output", 1)
			})
		}
	}
}

// The start was not executed: its work is done, only later.
func TestLostStartIsReleasedByGoneAfterReadings(t *testing.T) {
	for _, n := range []int{1, 3, 5} {
		r, m, _ := lostRunning(t)
		r.Config.GoneAfter = n
		m.job = ""
		all := r.game.modules
		r.game.modules = all[:1]
		r.run(5 * time.Minute)
		r.game.modules = all
		for range n - 1 {
			r.next(Tick)
		}
		r.wantCalls("start_job", 1)
		r.run(5 * Tick)
		r.wantCalls("start_job", 2)
	}
}

// The call runs elsewhere and late: the readings before that prove nothing.
func TestReadingsWithinHoldForDoNotCount(t *testing.T) {
	r := newRig(t)
	r.game.add("2")
	r.goalOf(10)
	r.Config.HoldFor = DefaultUnconfirmedFor
	r.game.on("start_job", answer{err: gp.ErrOutcomeUnknown})
	r.tick()
	r.wantCalls("start_job", 1)
	r.run(80 * time.Second)
	m := r.game.module("2")
	m.job = job("50", "7", "running", 10, true)
	r.outage(TCalmMax)
	r.clock.now = r.clock.now.Add(TCalmMax)
	r.blank(m, DefaultGoneAfter-1)
	r.run(TReplan)
	r.wantCalls("start_job", 1)
	r.wantKind(Started, 1)
	r.wantKind(ForeignJob, 0)
}

// As for the jobs that are known: after a long gap the readings count anew.
func TestReadingsBeforeALongGapDoNotCountForALostStart(t *testing.T) {
	r, m, _ := lostRunning(t)
	r.clock.now = r.clock.now.Add(TCalm)
	r.blank(m, DefaultGoneAfter-1)
	r.clock.now = r.clock.now.Add(maxGap)
	r.blank(m, DefaultGoneAfter-1)
	r.run(TReplan)
	r.wantCalls("start_job", 1)
	r.wantKind(Started, 1)
}

// The time named to the pilot is not in the past.
func TestHoldAfterTheLimitNamesATimeToCome(t *testing.T) {
	r, m, _ := lostRunning(t)
	r.restart()
	r.clock.now = r.clock.now.Add(time.Hour)
	m.job = ""
	r.next(0)
	h, held := r.holdOf("7", r.clock.now)
	if want := r.clock.now.Add((DefaultGoneAfter - 1) * Tick); !held || !h.until.Equal(want) {
		t.Errorf("%v %v, want %v", held, h.until, want)
	}
}

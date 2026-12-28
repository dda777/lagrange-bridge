package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/observe"
)

// long makes a job run for d more.
func long(job string, d time.Duration) string {
	return strings.Replace(job, `"seconds_left":60.0`, fmt.Sprintf(`"seconds_left":%.1f`, d.Seconds()), 1)
}

// handMade has the pilot's job for all of the goal in module "1", read once. The
// planner would do the work in module "2".
func handMade(t *testing.T, d time.Duration) (r *rig, all []*facility) {
	r = newRig(t)
	r.game.add("2")
	r.goalOf(10)
	r.put("1", long(job("555", "7", "running", 10, true), d))()
	r.tick()
	r.wantKind(ForeignJob, 1)
	return r, r.game.modules
}

// The start of all of the goal in module "1" brings no answer. After a stop its job
// counts as foreign, and then the readings lack it, or its module.
func TestOwnJobTakenForForeignIsNotMadeAgain(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for name, fault := range map[string]func(r *rig, all []*facility){
			"module away": func(r *rig, all []*facility) {
				r.game.modules = all[1:]
				r.run(6 * time.Minute)
				r.game.modules = all
			},
			"module away over a restart": func(r *rig, all []*facility) {
				r.game.modules = all[1:]
				r.run(3 * time.Minute)
				r.restart()
				r.run(3 * time.Minute)
				r.game.modules = all
			},
			"two readings without the job": func(r *rig, all []*facility) {
				r.asked = time.Time{} // A plan is due in the first.
				r.blank(all[0], 2)
			},
		} {
			t.Run(fmt.Sprintf("restart %v, %s", restart, name), func(t *testing.T) {
				r := newRig(t, step7(10))
				r.game.add("2")
				r.game.on("start_job", lost(r.put("1", long(job("50", "7", "running", 10, true), 3*time.Hour))))
				r.tick()
				r.wantCalls("start_job", 1)
				r.goalOf(10)
				r.control.State = StateIdle
				r.next(Tick)
				r.clock.now = r.clock.now.Add(10 * time.Minute)
				if restart {
					r.restart()
				}
				r.control.State = StateRunning
				r.run(time.Minute)
				fault(r, r.game.modules)
				r.run(TReplan)
				r.wantCalls("start_job", 1)
				if n := len(r.kinds(ForeignJob)); n < 1 {
					t.Error("the job is not reported as foreign")
				}
				r.game.finish("1")
				r.run(TReplan)
				r.wantCalls("collect_output", 0)
			})
		}
	}
}

func TestForeignJobOutOfSightIsNotMadeAgain(t *testing.T) {
	for name, between := range map[string]func(*rig){
		"running":    func(*rig) {},
		"restart":    func(r *rig) { r.restart() },
		"no reading": func(r *rig) { r.outage(2 * time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			r, all := handMade(t, 2*time.Hour)
			r.game.modules = all[1:]
			r.next(Tick)
			between(r)
			r.run(140 * time.Minute)
			r.wantCalls("start_job", 0)
			if d := r.kinds(Stuck); len(d) == 0 || d[0].ModuleID != "1" || !strings.Contains(d[0].Text, "planned again after") {
				t.Errorf("the pilot is not told of the wait: %+v", d)
			}
			if r.once() {
				t.Error("done without the job")
			}
			r.run(15 * time.Minute) // It is over 30 min after the job.
			if n := r.game.runs(); n != 10 {
				t.Errorf("%d runs started after the window", n)
			}
			if len(r.Snapshot().Others) != 0 || len(r.givenUp()) != 1 {
				t.Errorf("%+v, %+v", r.Snapshot().Others, r.givenUp())
			}
		})
	}
}

// What is remembered never makes a job ours: not when it comes back, nor after a
// restart, nor when it had been given up.
func TestForeignJobThatIsBackIsNotCollected(t *testing.T) {
	for _, away := range []time.Duration{time.Minute, time.Hour} {
		r, all := handMade(t, time.Minute)
		r.game.modules = all[1:]
		r.run(away)
		r.restart()
		r.game.modules = all
		r.game.finish("1")
		r.run(TReplan)
		for _, c := range r.game.all("collect_output") {
			if string(c.args["module_id"]) == "1" {
				t.Errorf("%v: %v", away, c)
			}
		}
		if _, ours := r.Snapshot().Own["1"]; ours {
			t.Errorf("%v: taken for ours", away)
		}
	}
}

// One or two readings without the job prove nothing, GoneAfter do, also for a job seen
// finished.
func TestForeignJobThatIsGoneIsPlannedAgain(t *testing.T) {
	r, all := handMade(t, 2*time.Hour)
	r.asked = time.Time{}
	r.blank(all[0], DefaultGoneAfter-1)
	r.next(Tick)
	r.asked = time.Time{}
	all[0].job = "" // Cancelled.
	r.run(time.Minute)
	if n := r.game.runs(); n != 10 {
		t.Errorf("%d runs started after the job was cancelled", n)
	}

	r, all = handMade(t, time.Minute)
	r.game.finish("1")
	r.next(Tick)
	all[0].job = ""
	for range DefaultGoneAfter - 1 {
		r.next(Tick)
		if n := len(r.Snapshot().Others); n != 1 {
			t.Error("a finished job is forgotten too early")
		}
	}
	r.next(Tick)
	if n := len(r.Snapshot().Others); n != 0 {
		t.Error("a finished job that was collected is still counted on")
	}
	r.run(time.Minute)
	if n := r.game.runs(); n != 10 {
		t.Errorf("%d runs started after the job was collected", n)
	}
}

// The game names the pilot's job when it refuses a start, and no reading shows it
// before its module goes away.
func TestForeignJobFromABusyReplyIsRemembered(t *testing.T) {
	r := newRig(t, step7(10))
	r.game.add("2")
	all := r.game.modules
	r.game.on("start_job", answer{raw: gameError("busy", `,"job":`+long(job("555", "7", "running", 10, true), time.Hour)), then: func() { r.game.modules = all[1:] }})
	r.tick()
	r.goalOf(10)
	r.run(80 * time.Minute)
	r.wantCalls("start_job", 1)
	r.run(15 * time.Minute)
	r.wantCalls("start_job", 2)
}

// The planner cannot count on a job without a product: the recipe is held instead.
func TestForeignJobOfUnknownOutputHoldsItsRecipe(t *testing.T) {
	r, all := handMade(t, time.Hour)
	r.planner.ask = nil
	r.planner.plan.Steps = []Step{on("2", 10)}
	r.game.modules = all[1:]
	r.run(80 * time.Minute)
	r.wantCalls("start_job", 0)
	r.run(15 * time.Minute)
	if n := r.game.runs(); n != 10 {
		t.Errorf("%d runs started", n)
	}
}

// The game says that a job is not ours, and the module goes away at once.
func TestJobThatIsNotOursAfterAllIsRemembered(t *testing.T) {
	r := newRig(t, step7(10))
	r.game.add("2")
	r.tick()
	r.goalOf(10)
	all := r.game.modules
	r.game.finish("1")
	r.game.on("collect_output", answer{raw: gameError("not_yours", ""), then: func() { r.game.modules = all[1:] }})
	r.run(20 * time.Minute)
	r.wantCalls("collect_output", 1)
	r.wantCalls("start_job", 1)
	if s := r.Snapshot(); len(s.Jobs) != 0 || len(s.Others) != 1 {
		t.Errorf("%+v", s)
	}
}

// All modules were out of sight, and the one with the job comes back first: that looks
// like another ship. Then the others are back, and it is not.
func TestForeignJobSeenWhileAwayIsRemembered(t *testing.T) {
	r := newRig(t)
	r.game.add("2")
	r.goalOf(10)
	all := r.game.modules
	r.game.recipes["7"] = recipe{covered: 0, maxRuns: 10}
	r.tick()
	r.game.modules = all[1:]
	r.next(Tick)
	r.game.modules = all[:1]
	r.put("1", long(job("555", "7", "running", 10, true), time.Hour))()
	r.next(Tick)
	if !r.away {
		t.Fatal("not taken for another ship")
	}
	r.game.modules = all[1:]
	r.game.recipes["7"] = recipe{covered: 100, maxRuns: 10}
	r.run(TReplan)
	r.wantCalls("start_job", 0)
}

func TestForeignJobsAreSavedApart(t *testing.T) {
	r, _ := handMade(t, time.Hour)
	s := r.Snapshot()
	if len(s.Jobs) != 0 || s.Others["1"].JobID != "555" || s.Version != 1 {
		// A program that does not know Others would take a job in Jobs for ours.
		t.Fatalf("%+v", s)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]any
	_ = json.Unmarshal(raw, &old)
	delete(old, "Others") // As the program before wrote it.
	raw, _ = json.Marshal(old)
	var before State
	if err := json.Unmarshal(raw, &before); err != nil {
		t.Fatal(err)
	}
	r.Engine = r.reborn()
	r.Restore(before)
	r.run(time.Minute)
	if s := r.Snapshot(); s.Others["1"].JobID != "555" {
		t.Errorf("%+v", s.Others)
	}
	r.wantCalls("start_job", 0)
	r.wantKind(Errors, 0)
}

// An endless job in a module that never comes back does not hold its work for ever,
// and there is an end to the list.
func TestForeignJobsAreBounded(t *testing.T) {
	r, all := handMade(t, 1000*24*time.Hour)
	r.game.modules = all[1:]
	r.next(Tick)
	first, known := r.missingSince["1"], r.jobs["1"]
	if end := r.jobEnd(known, first); !end.Equal(first.Add(maxForeignWait + DefaultOutOfSightFor)) {
		t.Errorf("until %v", end)
	}
	known.foreign = false
	if end := r.jobEnd(known, first); end.Before(first.Add(999 * 24 * time.Hour)) {
		t.Errorf("a job of ours only until %v", end)
	}

	r = newRig(t)
	r.init()
	r.jobs["ours"] = KnownJob{JobID: "1"}
	for i := range maxForeign + 5 {
		m := module{Module: observe.Module{ID: fmt.Sprint("m", i), Job: &observe.Job{ID: "2"}}, left: time.Duration(i) * time.Minute}
		r.know(m, true, r.clock.now)
	}
	s := r.Snapshot()
	if _, last := s.Others[fmt.Sprint("m", maxForeign+4)]; len(s.Others) != maxForeign || !last || len(s.Jobs) != 1 {
		t.Errorf("%d kept, %d of ours", len(s.Others), len(s.Jobs))
	}
}

// Every reading of the same job is not a change to save.
func TestForeignJobIsSavedOnce(t *testing.T) {
	hand := long(job("555", "7", "running", 5, true), time.Hour)
	for _, hand := range []string{hand, strings.Replace(hand, `"job_id":555,`, "", 1)} {
		r := newRig(t)
		saves := 0
		r.Config.Persist = func(State) error { saves++; return nil }
		r.put("1", hand)()
		r.tick()
		saves = 0
		for left := time.Hour - Tick; left > 50*time.Minute; left -= Tick {
			r.put("1", strings.Replace(hand, "3600.0", fmt.Sprintf("%.1f", left.Seconds()), 1))()
			r.next(Tick)
		}
		if saves != 0 {
			t.Errorf("%d saves: %s", saves, hand)
		}
	}
}

// makes gives a job of recipe 7 the product the planner counts on.
func makes(job string) string {
	return strings.TrimSuffix(job, "}") + `,"makes":[{"type_id":7,"quantity":10.0}]}`
}

// The plan in use has more of the recipe for another module: the work of a job named
// by a busy reply is off it at once, also if the next reading lacks the job. When the
// job is there again, its work is not taken off twice.
func TestForeignJobIsTakenOffThePlanBeforeItIsRead(t *testing.T) {
	hand := makes(long(job("555", "7", "running", 10, true), time.Hour))
	r := newRig(t, step7(5), on("2", 8))
	r.Config.ActionsPerTick = 1
	r.game.add("2")
	r.game.on("start_job", answer{raw: gameError("busy", `,"job":`+hand)})
	r.tick()
	if open := r.openSteps(); len(open) != 1 || open[0].left != 3 {
		t.Errorf("%+v", open)
	}
	r.next(Tick)
	r.put("1", hand)()
	r.next(Tick)
	if open := r.openSteps(); len(open) != 1 || open[0].left != 3 {
		t.Errorf("%+v", open)
	}
}

// The plan was made while the module was out of sight. If the job was counted on, the
// plan is right when the module is back; if it had been given up, it is not.
func TestPlanWhenTheModuleOfAForeignJobIsBack(t *testing.T) {
	for away, want := range map[time.Duration]int{6 * time.Minute: 8, 40 * time.Minute: 0} {
		hand := makes(job("555", "7", "running", 10, true))
		r := newRig(t, on("2", 8))
		r.game.add("2")
		r.game.recipes["7"] = recipe{covered: 0, maxRuns: 10}
		all := r.game.modules
		r.put("1", hand)()
		r.tick()
		r.game.modules = all[1:]
		r.run(away)
		r.asked = r.clock.now
		r.game.modules = all
		r.next(Tick)
		left := 0
		for _, s := range r.openSteps() {
			left += s.left
		}
		if left != want {
			t.Errorf("%d runs left after %v", left, away)
		}
	}
}

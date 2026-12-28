package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func (r *rig) goalOf5() { r.goalOf(5) }

// goalOf plans what is neither in a job of the industry nor collected, for the
// last module with a name.
func (r *rig) goalOf(goal int) {
	r.planner.ask = func(industry json.RawMessage) Plan {
		runs, free := jobsIn(industry)
		for _, d := range r.kinds(Collected) {
			runs += d.Runs
		}
		if runs >= goal || len(free) == 0 {
			return Plan{}
		}
		return Plan{Steps: []Step{{ModuleID: free[len(free)-1], RecipeID: "7", Runs: goal - runs}}}
	}
}

// vanished has a job of ours in module "3", which is then no longer listed.
func vanished(t *testing.T) (r *rig, all []*facility) {
	r = newRig(t)
	r.game.add("2")
	r.game.add("3")
	r.goalOf5()
	r.tick()
	r.after(Tick)
	all = r.game.modules
	r.game.modules = all[:2]
	return r, all
}

func TestJobInAVanishedModuleIsStillPlannedFor(t *testing.T) {
	r, _ := vanished(t)
	r.run(30 * time.Minute) // The job itself takes a minute.
	r.wantCalls("start_job", 1)
	if s := string(r.planner.industry); !strings.Contains(s, `"module_id":3`) || !strings.Contains(s, `"name":""`) {
		t.Error(s)
	}
	if r.clean || r.Snapshot().Own["3"] == "" {
		t.Error("the job is forgotten")
	}
	d := r.wantKind(Stuck, 3)[0]
	if d.ModuleID != "3" || d.Recipe != "R7" || !strings.Contains(d.Text, "no longer listed") {
		t.Errorf("%+v", d)
	}

	r.run(2 * time.Minute) // The window is over.
	if r.Snapshot().Own["3"] != "" {
		t.Error("still ours")
	}
	r.run(2 * replanSoon)
	if c := r.wantCalls("start_job", 2)[1]; string(c.args["module_id"]) != "2" {
		t.Error(c)
	}
	n := len(r.kinds(Stuck))
	if d := r.kinds(Stuck)[n-1]; d.ModuleID != "3" || !strings.Contains(d.Text, "given up") {
		t.Errorf("%+v", d)
	}
	r.wantKind(DroppedStep, 0) // Nothing was left of it.
	r.run(time.Hour)
	for _, d := range r.kinds(Stuck)[n:] {
		if d.ModuleID == "3" {
			t.Errorf("%+v", d)
		}
	}
}

func TestVanishedModuleBlocksDone(t *testing.T) {
	r, all := vanished(t)
	r.planner.ask = nil
	r.run(20 * time.Minute)
	if r.after(Tick) {
		t.Error("done with a job out of sight")
	}
	r.run(20 * time.Minute)
	if !r.after(Tick) {
		t.Error("not done after the window")
	}
	_ = all
}

func TestVanishedModuleComesBack(t *testing.T) {
	for name, away := range map[string]time.Duration{"in time": 20 * time.Minute, "late": 40 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			r, all := vanished(t)
			r.run(away)
			r.game.modules = all
			r.game.finish("3")
			r.run(5 * Tick)
			if c := r.wantCalls("collect_output", 1)[0]; string(c.args["module_id"]) != "3" {
				t.Error(c)
			}
			r.wantKind(ForeignJob, 0)
			if len(r.Snapshot().Jobs) != len(r.game.all("start_job"))-1 {
				t.Errorf("%+v", r.Snapshot().Jobs)
			}
		})
	}
}

func TestVanishedModuleComesBackWithoutTheJob(t *testing.T) {
	r, all := vanished(t)
	r.run(time.Minute)
	r.game.modules = all
	r.put("3", "")()
	r.run((DefaultGoneAfter - 1) * Tick)
	if len(r.Snapshot().Jobs) != 1 {
		t.Error("forgotten too early")
	}
	r.after(Tick)
	r.game.modules = all[:2]
	stuck := len(r.kinds(Stuck))
	r.run(time.Hour)
	if s := r.Snapshot(); len(s.Jobs) != 0 {
		t.Errorf("%+v", s.Jobs)
	}
	r.wantKind(Stuck, stuck)
}

func TestVanishedModuleIsKnownAfterARestart(t *testing.T) {
	r, all := vanished(t)
	r.restart()
	r.run(20 * time.Minute)
	r.wantCalls("start_job", 1)
	if r.after(Tick) {
		t.Error("done")
	}
	r.game.modules = all
	r.game.finish("3")
	r.run(3 * Tick)
	r.wantCalls("collect_output", 1)

	r, _ = vanished(t)
	r.run(time.Minute)
	r.restart()
	r.run(40 * time.Minute)
	r.wantCalls("start_job", 2)
}

// The module is gone before the job was read once: what it makes is known from
// the recipe.
func TestModuleVanishesRightAfterTheStart(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.game.on("list_recipes", answer{raw: `{"recipes":[{"recipe_id":7,"name":"R7","max_runs":9,"runs_covered":9,"run_seconds":240.0,"outputs_per_run":[{"name":"Plate","type_id":88,"per_run":2.0,"unit":"units"}]}]}`})
	r.tick()
	r.game.modules = r.game.modules[1:]
	r.planner.plan.Steps = nil
	r.run(TReplan + Tick)
	var industry struct {
		Modules []struct {
			ID   json.RawMessage `json:"module_id"`
			Name string
			Job  *struct {
				State string
				Runs  float64
				Makes []struct {
					Quantity float64
					TypeID   int    `json:"type_id"`
					TypeName string `json:"type_name"`
				}
			}
		}
	}
	if err := json.Unmarshal(r.planner.industry, &industry); err != nil {
		t.Fatal(err)
	}
	if len(industry.Modules) != 2 {
		t.Fatalf("%s", r.planner.industry)
	}
	m := industry.Modules[1]
	if string(m.ID) != "1" || m.Name != "" || m.Job == nil || m.Job.State != "running" || m.Job.Runs != 5 || len(m.Job.Makes) != 1 ||
		m.Job.Makes[0].Quantity != 10 || m.Job.Makes[0].TypeID != 88 || m.Job.Makes[0].TypeName != "Plate" {
		t.Errorf("%s", r.planner.industry)
	}
	r.run(43 * time.Minute) // 20 min of work are not over yet with the half hour.
	if r.Snapshot().Own["1"] == "" {
		t.Error("given up too early")
	}
	r.run(5 * time.Minute)
	if r.Snapshot().Own["1"] != "" {
		t.Error("kept too long")
	}
}

func TestFinishTimeFollowsThePausedJob(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.tick()
	r.put("1", strings.Replace(r.game.module("1").job, "running", "paused", 1))()
	saves := 0
	r.Config.Persist = func(State) error { saves++; return nil }
	r.run(time.Hour)
	if saves == 0 || saves > 80 {
		t.Errorf("%d saves in an hour", saves)
	}
	r.game.modules = r.game.modules[1:]
	r.run(25 * time.Minute)
	if r.Snapshot().Own["1"] == "" {
		t.Error("given up too early")
	}
}

func TestReadyJobDoesNotMoveItsFinishTime(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.tick()
	r.game.finish("1")
	r.control.Excluded = map[string]bool{"1": true}
	r.after(Tick)
	r.after(TAct) // Read as ready twice.
	due := r.Snapshot().Jobs["1"].Due
	r.run(time.Hour)
	if k := r.Snapshot().Jobs["1"]; k.State != "ready" || due.After(r.clock.now) || k.Due.Sub(due).Abs() > dueDrift {
		t.Errorf("%v, want %v", k.Due, due)
	}
}

func TestClockSetBackMovesTheWindow(t *testing.T) {
	r, _ := vanished(t)
	r.after(Tick)
	r.clock.now = r.clock.now.Add(-24 * time.Hour)
	r.run(35 * time.Minute)
	if r.Snapshot().Own["3"] != "" {
		t.Error("the window has moved with the clock")
	}
}

// The plan of the time when the job was given up does not know that it is back.
func TestJobThatComesBackIsTakenOffThePlan(t *testing.T) {
	r, all := vanished(t)
	all[1].online = false // Nobody can start the work that is planned again.
	r.run(32 * time.Minute)
	if len(r.steps) != 1 || r.steps[0].ModuleID != "2" || r.steps[0].left != 5 {
		t.Fatalf("%+v", r.openSteps())
	}
	r.asked = r.clock.now
	r.game.modules, all[1].online = all, true
	r.next(Tick)
	r.run(TReplan)
	r.wantCalls("start_job", 1)
}

func TestKnownJobFollowsTheReadings(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("list_recipes", answer{raw: `{"recipes":[{"recipe_id":7,"max_runs":9,"runs_covered":9,"run_seconds":12.0}]}`})
	r.tick()
	if k := r.Snapshot().Jobs["1"]; k.Read || !k.Due.Equal(r.clock.now.Add(time.Minute)) {
		t.Errorf("%+v", k)
	}
	r.after(Tick)
	if k := r.Snapshot().Jobs["1"]; !k.Read || k.State != "running" {
		t.Errorf("%+v", k)
	}
	r.game.finish("1") // Sooner than it said.
	r.control.Excluded = map[string]bool{"1": true}
	r.after(Tick)
	if k := r.Snapshot().Jobs["1"]; k.State != "ready" || !k.Due.Equal(r.clock.now) {
		t.Errorf("%+v", k)
	}

	r = newRig(t, step7(5))
	r.tick()
	if k := r.Snapshot().Jobs["1"]; !k.Due.Equal(r.clock.now) { // Not known.
		t.Errorf("%+v", k)
	}
}

func TestListedJobIsPlannedForOnce(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.run(TReplan + Tick)
	if runs, _ := jobsIn(r.planner.industry); runs != 5 {
		t.Errorf("%s", r.planner.industry)
	}
}

func TestAnotherJobInTheModuleThatCameBack(t *testing.T) {
	r, all := vanished(t)
	r.run(time.Minute)
	r.game.modules = all
	r.put("3", job("777", "8", "running", 1, true))()
	r.after(Tick)
	if s := r.Snapshot(); len(s.Jobs) != 0 {
		t.Errorf("%+v", s.Jobs)
	}
}

func TestJobGivenUpIsNotReportedAsCollected(t *testing.T) {
	r, all := vanished(t)
	r.planner.ask = nil
	r.run(40 * time.Minute)
	r.game.modules = all
	r.put("3", "")()
	r.run(3 * Tick)
	r.wantKind(Collected, 0)
}

// Both giving a job up and finding it again change what is left to do.
func TestGivenUpAndRecognizedJobsRequestAPlan(t *testing.T) {
	r, all := vanished(t)
	r.planner.ask = nil
	r.planner.plan.Steps = []Step{{ModuleID: "2", RecipeID: "8", Runs: 1}}
	r.game.recipes["8"] = recipe{covered: 0, maxRuns: 5}
	r.run(29 * time.Minute)
	quiet := func() { r.asked, r.replanDue = r.clock.now, false }
	for range 30 {
		quiet()
		r.next(Tick)
		if r.Snapshot().Own["3"] == "" {
			break
		}
	}
	if r.Snapshot().Own["3"] != "" || !r.replanDue {
		t.Error("no plan is due after the job was given up")
	}
	quiet()
	r.game.modules = all
	r.next(Tick)
	if r.Snapshot().Own["3"] == "" || !r.replanDue {
		t.Error("no plan is due after the module came back")
	}
}

func TestModuleVanishesRightAfterABusyReply(t *testing.T) {
	r := newRig(t, step7(5))
	r.Config.ActionsPerTick = 1
	r.game.add("2")
	r.game.on("start_job", lost(nil), answer{raw: gameError("busy", `,"job":`+job("50", "7", "running", 5, true))})
	r.tick()
	r.after(TCalm)
	r.next(Tick)
	r.wantKind(Started, 1)
	if k := r.Snapshot().Jobs["1"]; k.JobID != "50" || !strings.Contains(string(k.Entry), `"module_id":1,`) {
		t.Errorf("%+v", k)
	}
}

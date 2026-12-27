package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"
	"time"
)

// decisionKinds is the closed list the site knows. A kind must be added there first.
var decisionKinds = []string{
	"collected", "started", "start_unconfirmed", "stack_refused", "foreign_job", "waiting_input", "cargo_full", "replanned",
	"stuck", "errors", "dropped_step", "refused_start", "no_plan", "budget", "waiting_pilot", "waiting_over",
}

func TestKindsAreTheClosedList(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "engine.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Doc.Text() == "Kinds of decisions.\n" {
			for _, spec := range g.Specs {
				for _, v := range spec.(*ast.ValueSpec).Values {
					kind, err := strconv.Unquote(v.(*ast.BasicLit).Value)
					if err != nil {
						t.Fatal(err)
					}
					got = append(got, kind)
				}
			}
		}
	}
	if !slices.Equal(got, decisionKinds) {
		t.Errorf("%q, the site knows %q", got, decisionKinds)
	}
}

// open replays the feed as the site does and returns the stops that last. Each
// must be closed once and only if it was open.
func (r *rig) open() (reasons []string) {
	r.t.Helper()
	for _, d := range r.feed {
		key := d.Reason + d.Recipe
		at := slices.Index(reasons, key)
		switch {
		case d.Kind == WaitingPilot && at < 0:
			reasons = append(reasons, key)
		case d.Kind == WaitingOver && at < 0:
			r.t.Errorf("%+v ends nothing", d)
		case d.Kind == WaitingOver:
			reasons = slices.Delete(reasons, at, at+1)
		}
	}
	return reasons
}

func (r *rig) wantOpen(n int, want ...string) {
	r.t.Helper()
	if got := r.open(); !slices.Equal(got, want) || len(r.kinds(WaitingOver)) != n {
		r.t.Fatalf("open %q, want %q; %d closed, want %d: %+v", got, want, len(r.kinds(WaitingOver)), n, r.kinds(WaitingOver))
	}
}

func TestStopForAnotherShipIsClosed(t *testing.T) {
	for name, end := range map[string]func(r *rig, old []*facility){
		"back home":        func(r *rig, old []*facility) { r.game.modules = old },
		"back home paused": func(r *rig, old []*facility) { r.game.modules, r.control.State = old, StatePaused },
		"resume":           func(r *rig, _ []*facility) { r.control.Resume++ },
		"goal":             func(r *rig, _ []*facility) { r.control.Goal = "new" },
	} {
		for _, restart := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				r, stock, old := boarded(t)
				r.run(time.Minute)
				r.wantOpen(0, "away")
				if restart {
					r.restart()
				}
				end(r, old)
				*stock = 10
				r.run(time.Minute)
				r.wantOpen(1)
				if d := r.kinds(WaitingOver)[0]; d.Reason != ReasonAway || d.Resume != r.control.Resume || d.Text == "" {
					t.Errorf("%+v", d)
				}
				r.restart()
				r.run(time.Minute)
				r.wantOpen(1)
			})
		}
	}
}

func TestStopForOneShipIsClosedBeforeTheNext(t *testing.T) {
	r, _, _ := boarded(t)
	r.run(time.Minute)
	r.control.Resume++
	r.game.modules = []*facility{{id: "21", name: "Printer", online: true}}
	r.run(time.Minute)
	r.wantOpen(1, "away")
	r.wantWaiting(ReasonAway, 2)
	r.control.Resume++
	r.run(time.Minute)
	r.wantOpen(2)
}

// It was away, and nobody was told: the engine was paused.
func TestUnannouncedStopIsNotClosed(t *testing.T) {
	r, _, old := boarded(t)
	r.control.State = StatePaused
	r.run(time.Minute)
	r.game.modules = old
	r.run(time.Minute)
	r.wantKind(WaitingPilot, 0)
	r.wantOpen(0)
}

func TestBudgetStopIsClosed(t *testing.T) {
	for name, end := range map[string]func(*rig){
		"resume": func(r *rig) { r.control.Resume++ },
		"goal":   func(r *rig) { r.control.Goal = "new" },
	} {
		for _, restart := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				r := newRig(t, step7(5))
				r.tick()
				r.produce(time.Hour)
				r.wantOpen(0, "budgetR7")
				if restart {
					r.restart()
				}
				end(r)
				r.planner.plan.Steps = nil
				r.produce(time.Hour)
				r.wantOpen(1)
				if d := r.kinds(WaitingOver)[0]; d.Reason != ReasonBudget || d.Recipe != "R7" || d.Resume != r.control.Resume {
					t.Errorf("%+v", d)
				}
			})
		}
	}
}

func TestRestartKeepsAStopOpen(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.produce(time.Hour)
	for range 3 {
		r.restart()
		r.produce(time.Minute)
	}
	r.wantWaiting(ReasonBudget, 4)
	r.wantOpen(0, "budgetR7")
	r.control.Resume++
	r.planner.plan.Steps = nil
	r.produce(time.Minute)
	r.wantOpen(1)
}

func TestDecisionsNameTheResume(t *testing.T) {
	r := newRig(t, step7(5))
	r.control.Resume = 7
	r.tick()
	r.produce(time.Hour)
	if d := r.wantWaiting(ReasonBudget, 1)[0]; d.Resume != 7 {
		t.Errorf("%+v", d)
	}
	r.control.Resume = 8
	from := len(r.feed)
	r.produce(time.Hour)
	for _, d := range r.feed[from:] {
		if d.Resume != 8 {
			t.Errorf("%+v", d)
		}
	}
	r.restart()
	from = len(r.feed)
	r.control.State = StatePaused
	r.control.Resume = 3
	r.game.module("1").job = job("50", "8", "running", 1, false)
	r.run(Tick)
	if len(r.feed) == from || r.feed[from].Resume != 3 {
		t.Errorf("%+v", r.feed[from:])
	}
}

func TestGoalAndResumeChangeTogether(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.produce(time.Hour)
	r.control.Goal, r.control.Resume = "new", 4
	r.next(Tick)
	r.wantOpen(1)
	if d := r.kinds(WaitingOver)[0]; d.Resume != 4 {
		t.Errorf("%+v", d)
	}
}

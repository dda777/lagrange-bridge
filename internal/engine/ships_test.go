package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func ship(ids ...string) (modules []*facility) {
	for _, id := range ids {
		modules = append(modules, &facility{id: id, name: "Printer", online: true})
	}
	return modules
}

// seenElsewhere has a goal of 10 runs at home, in modules "1" and "2". Then the pilot
// has looked at another ship, where a job of all these runs has 3 h left.
func seenElsewhere(t *testing.T) (r *rig, home, other []*facility) {
	r = newRig(t)
	r.game.add("2")
	r.goalOf(10)
	r.game.recipes["7"] = recipe{covered: 0, maxRuns: 10}
	home, other = r.game.modules, ship("11", "12")
	r.tick()
	other[0].job = makes(long(job("555", "7", "running", 10, true), 3*time.Hour))
	r.game.modules = other
	r.run(time.Minute)
	r.game.modules = home
	r.game.recipes["7"] = recipe{covered: 100, maxRuns: 10}
	return r, home, other
}

func TestJobInAnotherShipIsNotWaitedForAfterAResume(t *testing.T) {
	for _, restart := range []bool{false, true} {
		r, _, _ := seenElsewhere(t)
		r.run(time.Hour)
		r.wantCalls("start_job", 0) // It may be this ship after all.
		if d := r.kinds(Stuck); !strings.Contains(d[len(d)-1].Text, "another ship: if it is, continue") {
			t.Errorf("the pilot is not told what to do: %+v", d)
		}
		r.control.Goal = "new"
		r.run(5 * time.Minute)
		r.wantCalls("start_job", 0)
		if restart {
			r.restart()
		}
		r.control.Resume++
		r.run(2 * time.Minute)
		if n := r.game.runs(); n != 10 || len(r.givenUp()) != 1 || len(r.Snapshot().Others) != 0 {
			t.Errorf("restart %v: %d runs, %+v", restart, n, r.givenUp())
		}
	}
}

// The press comes with the first reading at home: three are needed all the same, as for
// a module that was given another id.
func TestResumeAtHomeNeedsThreeReadings(t *testing.T) {
	r, _, _ := seenElsewhere(t)
	r.next(Tick)
	r.control.Resume++
	r.next(Tick)
	if len(r.Snapshot().Others) != 1 {
		t.Error("given up after two readings")
	}
	calls := len(r.game.actions())
	r.next(Tick)
	if len(r.Snapshot().Others) != 0 || len(r.game.actions()) != calls {
		t.Errorf("%+v, %v", r.Snapshot().Others, r.game.actions())
	}
}

// A look at the other ship is a new wait, and the word of before is not for it.
func TestResumeIsForTheJobsSeenBefore(t *testing.T) {
	r, home, other := seenElsewhere(t)
	r.next(Tick)
	r.control.Resume++
	r.next(Tick)
	r.game.modules = other
	r.next(Tick)
	r.game.modules = home
	r.run(time.Hour)
	r.wantCalls("start_job", 0)
	r.control.Resume++
	r.run(2 * time.Minute)
	if n := r.game.runs(); n != 10 {
		t.Errorf("%d runs", n)
	}
}

// The word was given at home. Then the pilot goes on in the other ship, and that is
// home, with its job out of sight.
func TestResumeAtHomeIsNotForTheNextHome(t *testing.T) {
	r, _, other := seenElsewhere(t)
	r.next(Tick)
	r.control.Resume++
	r.next(Tick)
	r.game.modules = other[1:]
	r.next(Tick)
	r.control.Resume++
	r.run(time.Hour)
	r.wantCalls("start_job", 0)
	if s := r.Snapshot(); s.Away || !slices.Equal(s.Modules, []string{"12"}) {
		t.Errorf("%v %v", s.Away, s.Modules)
	}
}

// Our own job in the ship the work has left is the work of this goal.
func TestOurJobInAnotherShipIsWaitedFor(t *testing.T) {
	r := newRig(t)
	r.goalOf(10)
	r.tick()
	r.setLeft("1", "10800.0")
	r.next(Tick)
	r.game.modules = ship("11", "12")
	r.run(time.Minute)
	for range 3 {
		r.control.Resume++
		r.run(5 * time.Minute)
	}
	r.wantCalls("start_job", 1)
}

// However often the pilot asks to go on, a job in the ship that is home is counted on
// while no reading shows it.
func TestResumeForgetsNoJobAtHome(t *testing.T) {
	old := func(r *rig) { // A state as the program before wrote it.
		s := r.Snapshot()
		s.Ships = nil
		r.Engine = r.reborn()
		r.Restore(s)
	}
	for name, hide := range map[string]func(r *rig, home []*facility){
		"module not listed": func(r *rig, home []*facility) { r.game.modules = home[1:] },
		"restart": func(r *rig, home []*facility) {
			r.game.modules = home[1:]
			r.next(Tick)
			r.restart()
		},
		"old state": func(r *rig, home []*facility) {
			r.game.modules = home[1:]
			r.next(Tick)
			old(r)
		},
		// Home is only module "2" in the old state, then module "1" looks like another ship.
		"old state, seen like another ship": func(r *rig, home []*facility) {
			r.game.modules = home[1:]
			r.next(Tick)
			old(r)
			r.game.modules = home[:1]
			r.run(time.Minute)
			r.game.modules = home[1:]
		},
		// None is listed, and the one with the job is back first.
		"seen like another ship": func(r *rig, home []*facility) {
			r.game.modules = home[1:]
			r.next(Tick)
			r.game.modules = nil
			r.next(Tick)
			r.game.modules = home[:1]
			r.run(time.Minute)
			if !r.away {
				r.t.Fatal("not taken for another ship")
			}
			r.game.modules = home[1:]
		},
		"modules leave one by one": func(r *rig, home []*facility) {
			r.game.modules = append(ship("3"), home[1])
			r.next(Tick)
			r.game.modules = ship("3", "4")
			r.next(Tick)
			r.game.modules = ship("4")
		},
		"a look at another ship": func(r *rig, home []*facility) {
			r.game.modules = ship("11")
			r.run(time.Minute)
			r.game.modules = home[1:]
		},
		// All get another id, and the pilot goes on. Then the one with the job is away.
		"renumbered": func(r *rig, home []*facility) {
			renumbered := ship("101", "102")
			renumbered[0].job = home[0].job
			r.game.modules = renumbered
			r.run(time.Minute)
			r.control.Resume++
			r.next(Tick)
			r.game.modules = renumbered[1:]
		},
		"one renumbered": func(r *rig, home []*facility) {
			other := ship("101")
			other[0].job = home[0].job
			r.game.modules = append(other, home[1])
			r.next(Tick)
			r.game.modules = home[1:]
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, home := handMade(t, 3*time.Hour)
			hide(r, home)
			for range 6 {
				r.run(5 * time.Minute)
				r.control.Resume++
			}
			r.run(time.Minute)
			r.wantCalls("start_job", 0)
			if r.away || len(r.Snapshot().Others) == 0 {
				t.Errorf("away %v, %+v", r.away, r.Snapshot().Others)
			}
		})
	}
}

func TestShipsAreToldApartByTheirModules(t *testing.T) {
	r, home, other := seenElsewhere(t)
	r.next(Tick)
	want := [][]string{{"1", "2"}, {"11", "12"}}
	if s := r.Snapshot(); fmt.Sprint(s.Ships) != fmt.Sprint(want) || s.Version != 1 {
		t.Errorf("%v", s.Ships)
	}
	saves := 0
	r.Config.Persist = func(State) error { saves++; return nil }
	r.restart()
	for range 5 {
		r.join(nil)
		r.next(Tick)
	}
	if saves != 0 || fmt.Sprint(r.Snapshot().Ships) != fmt.Sprint(want) {
		t.Errorf("%d saves, %v", saves, r.Snapshot().Ships)
	}
	// Seen together once, they are one ship for good.
	r.game.modules = append(slices.Clone(home), other...)
	r.next(Tick)
	r.game.modules = home
	r.next(Tick)
	if r.inAnotherShip("11") || len(r.Snapshot().Ships) != 1 {
		t.Errorf("%v", r.Snapshot().Ships)
	}
}

func TestShipsAreBounded(t *testing.T) {
	r := newRig(t)
	r.tick()
	for i := range maxShips + 5 {
		r.game.modules = ship(fmt.Sprint(100 + i))
		r.next(Tick)
	}
	last := fmt.Sprint(100 + maxShips + 4)
	if s := r.Snapshot(); len(s.Ships) != maxShips || s.Ships[0][0] != "1" || s.Ships[maxShips-1][0] != last {
		t.Errorf("%v", s.Ships)
	}
	if r.inAnotherShip("100") || !r.inAnotherShip(last) || r.inAnotherShip("1") {
		t.Error("what is not known counts as another ship, or the other way round")
	}
}

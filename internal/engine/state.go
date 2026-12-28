package engine

import (
	"maps"
	"reflect"
	"slices"
	"time"
)

// StateVersion is the version of State this engine reads.
const StateVersion = 1

// restoredFor is the age limit of an attempt at the first reading after Restore:
// a job found then may have been started long before.
const restoredFor = 24 * time.Hour

// State belongs to one character and not to one goal. It must outlive the program:
// without it a restarted engine would take its own jobs for foreign ones and forget
// what it has spent.
type State struct {
	Version     int
	Own         map[string]string    // module id -> job id
	Unconfirmed map[string][]Attempt // module id -> lost attempts
	Jobs        map[string]KnownJob  // module id -> the job of Own in it
	// Others: module id -> the job in it that the engine did not start. A program
	// that does not know this field only forgets these jobs.
	Others map[string]KnownJob
	// MissingSince: module id -> the first reading without the module. It holds
	// only modules with a job in Jobs that is not given up, or in Others, or with a
	// lost attempt.
	MissingSince map[string]time.Time
	// Modules holds the ids of the last good reading at home, sorted. A reading
	// that has none of them is of another place, as a rule another ship.
	Modules []string
	// Ships: the modules that were ever listed together, or by a chain of readings, one
	// list for each ship. State of a program that did not know this field counts as of
	// one ship.
	Ships [][]string
	// Away: the last good reading was of another place, and the pilot has not
	// asked to go on there.
	Away      bool
	Acted     time.Time
	Stacked   time.Time
	CalmUntil time.Time
	Calm      time.Duration
	// By command: the calls in a row without an answer, and the time until which
	// it is not called after too many of them.
	LostInRow    map[string]int
	StoppedUntil map[string]time.Time
	StartedRuns  map[string]int // recipe id -> runs, since the goal changed
	Budget       map[string]int // recipe id -> runs
	// BudgetSet: Budget comes from a complete plan.
	BudgetSet bool
	// Exhausted: recipe id -> name, of the recipes with no runs left.
	Exhausted map[string]string
	// Rearmed: of them, those for which the pilot has asked to go on, and no plan
	// that has them, or a complete one, has come since. Rearm: there are any.
	Rearmed map[string]bool
	Rearm   bool
	// Raised: recipe id -> true, of those whose budget was raised because the pilot asked.
	Raised map[string]bool
	// Waiting: recipe id -> true, of the Exhausted ones announced by a WaitingPilot
	// with no WaitingOver yet. WaitingAway: the same for the other ship.
	Waiting     map[string]bool
	WaitingAway bool
	// NoRoom: module id -> the finished job in it that did not fit into the hold.
	NoRoom map[string]NoRoom
	// Goal and Resume are the last ones seen in Control.
	Goal   string
	Resume uint64
}

// Snapshot returns a copy of the state.
func (e *Engine) Snapshot() State {
	e.init()
	s := State{
		Version:      StateVersion,
		Own:          maps.Clone(e.own),
		Unconfirmed:  map[string][]Attempt{},
		Jobs:         map[string]KnownJob{},
		Others:       map[string]KnownJob{},
		MissingSince: maps.Clone(e.missingSince),
		Modules:      slices.Clone(e.home),
		Ships:        [][]string{},
		Away:         e.away,
		Acted:        e.acted,
		Stacked:      e.stacked,
		CalmUntil:    e.calmUntil,
		Calm:         e.calm,
		LostInRow:    maps.Clone(e.lostInRow),
		StoppedUntil: maps.Clone(e.stoppedUntil),
		StartedRuns:  maps.Clone(e.started),
		Budget:       maps.Clone(e.budget),
		BudgetSet:    e.budgetSet,
		Exhausted:    maps.Clone(e.exhausted),
		Rearmed:      maps.Clone(e.rearmed),
		Raised:       maps.Clone(e.raised),
		Rearm:        len(e.rearmed) > 0,
		Waiting:      maps.Clone(e.waits),
		WaitingAway:  e.told,
		NoRoom:       maps.Clone(e.noRoom),
		Goal:         e.goal,
		Resume:       e.resumed,
	}
	for _, ship := range e.ships {
		s.Ships = append(s.Ships, slices.Clone(ship))
	}
	for id, known := range e.jobs {
		if known.foreign {
			known.foreign = false // The field says so.
			s.Others[id] = known
		} else {
			s.Jobs[id] = known
		}
	}
	for id, list := range e.unconfirmed {
		if list = lostOnly(list); len(list) > 0 {
			s.Unconfirmed[id] = list
		}
	}
	return s
}

// lostOnly copies the attempts worth keeping. A refused one is not: by the next
// run of the program such a job was rather started by hand.
func lostOnly(list []Attempt) []Attempt {
	var kept []Attempt
	for _, a := range list {
		if a.Lost {
			a.free = 0 // Counts the readings of this run of the program.
			kept = append(kept, a)
		}
	}
	return kept
}

// Restore takes over a state stored earlier. It is called before the first
// Tick. An empty State is accepted and changes nothing.
func (e *Engine) Restore(s State) {
	e.init()
	if s.Version != StateVersion {
		if !reflect.DeepEqual(s, State{}) {
			e.alert("restore", Decision{Kind: Errors, Text: "the saved state is of another version and was not read: jobs started before count as foreign"})
		}
		return
	}
	maps.Copy(e.own, s.Own)
	for id, known := range s.Others {
		known.foreign = true
		e.jobs[id] = known
	}
	maps.Copy(e.jobs, s.Jobs)
	maps.Copy(e.missingSince, s.MissingSince)
	e.home, e.away = slices.Clone(s.Modules), s.Away
	for _, ship := range s.Ships {
		e.joinIDs(slices.Clone(ship))
	}
	if len(s.Ships) == 0 {
		// Which of these modules were in another ship is not known.
		ids := slices.Clone(s.Modules)
		for _, of := range []map[string]KnownJob{s.Jobs, s.Others} {
			ids = slices.AppendSeq(ids, maps.Keys(of))
		}
		ids = slices.AppendSeq(ids, maps.Keys(s.Own))
		ids = slices.AppendSeq(ids, maps.Keys(s.Unconfirmed))
		e.joinIDs(slices.AppendSeq(ids, maps.Keys(s.MissingSince)))
	}
	for id, list := range s.Unconfirmed {
		if list = lostOnly(list); len(list) > 0 {
			e.unconfirmed[id] = list
		}
	}
	maps.Copy(e.started, s.StartedRuns)
	maps.Copy(e.budget, s.Budget)
	maps.Copy(e.exhausted, s.Exhausted)
	maps.Copy(e.rearmed, s.Rearmed)
	maps.Copy(e.raised, s.Raised)
	// These stops go on. They are announced again, and closed once.
	maps.Copy(e.noRoom, s.NoRoom)
	maps.Copy(e.waits, s.Waiting)
	maps.Copy(e.again, s.Waiting)
	e.told, e.toldBefore = s.WaitingAway, s.WaitingAway
	e.acted, e.stacked, e.calmUntil = s.Acted, s.Stacked, s.CalmUntil
	e.calm, e.budgetSet = s.Calm, s.BudgetSet
	maps.Copy(e.lostInRow, s.LostInRow)
	maps.Copy(e.stoppedUntil, s.StoppedUntil)
	e.goal, e.resumed = s.Goal, s.Resume
	e.restored = true
	now := e.now()
	e.turnBack(now)
	for id, known := range e.jobs {
		// The job was read before now, so no more than was left then is left.
		m, _ := parseModule(known.Entry)
		if latest := now.Add(m.left); known.Due.After(latest) {
			known.Due = latest
			e.jobs[id] = known
		}
	}
	e.saved = e.Snapshot()
}

// saveAfterTick saves what the tick has changed.
func (e *Engine) saveAfterTick() {
	started := e.unsaved
	e.unsaved = nil
	if e.save() {
		return
	}
	if started != nil {
		started.Kind, started.Text = Errors, "the job runs and is tracked, but the state could not be saved: after a restart it may count as foreign"
		e.alert("persist:started", *started)
		return
	}
	e.reportUnsaved()
}

func (e *Engine) reportUnsaved() {
	e.alert("persist", Decision{Kind: Errors, Text: "the state could not be saved, no job is started until it can be"})
}

// save hands the state to Config.Persist if it has changed.
func (e *Engine) save() bool {
	s := e.Snapshot()
	if e.Config.Persist == nil || reflect.DeepEqual(s, e.saved) {
		return true
	}
	if e.Config.Persist(s) != nil {
		return false
	}
	// Not s: the caller may keep it and change it.
	e.saved = e.Snapshot()
	return true
}

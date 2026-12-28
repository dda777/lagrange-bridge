package engine

import (
	"maps"
	"slices"
	"time"
)

// DefaultUnconfirmedFor outlasts the delivery of a call through the site (90 s)
// and the time limit of the game's program (60 s) together.
const DefaultUnconfirmedFor = 180 * time.Second

// maxAttempts is how many attempts are kept for a module.
const maxAttempts = 4

// Attempt is a start_job that is not known to have started a job. It is kept to
// recognize that job if it appears.
type Attempt struct {
	RecipeID string
	Recipe   string // its name
	Runs     int
	// Takes is how long the job runs, 0 if that is not known.
	Takes time.Duration
	At    time.Time
	// WithItems: the call named the stacks to use.
	WithItems bool
	// Lost: the game did not say what became of the start. Otherwise it refused.
	Lost bool
	// Brief: the engine was idle since, or kept out of the module, so the pilot may
	// have started a job by hand. SeenFree: GoneAfter readings in a row have shown
	// the module without a job. Both shorten the time in which a job is taken for
	// the one of this start, see match, and stay once they are set: no later reading,
	// gap or restart makes a job of the pilot less likely.
	Brief, SeenFree bool

	// free counts the readings in a row that show the module without a job. Those
	// within HoldFor do not count: the call may be executed after them.
	free int
}

func (e *Engine) unconfirmedFor() time.Duration {
	if e.Config.UnconfirmedFor > 0 {
		return max(e.Config.UnconfirmedFor, e.Config.HoldFor)
	}
	return max(DefaultUnconfirmedFor, e.Config.HoldFor)
}

// settleFor is how old a lost attempt may be to have started a job that is seen
// now, unless match knows better. An old attempt is dropped after GoneAfter free
// readings, so one still here was young before them: if the engine was off or got no
// reading then, nobody could see the job earlier, and the first readings since may
// have lacked it.
func (e *Engine) settleFor(moduleID string) time.Duration {
	if e.stoodAside[moduleID] {
		return e.unconfirmedFor()
	}
	return max(restoredFor, e.unconfirmedFor())
}

// standAside is called in every tick that keeps the engine out of modules: the pilot
// may start jobs there by hand. A module that is out of sight is left until it is
// back: the window of its starts runs on. So is everything until the first reading
// after Restore, which may show a job of long before.
func (e *Engine) standAside(control Control) {
	if e.restored {
		return
	}
	for id := range e.unconfirmed {
		if control.State == StateRunning && !control.bars(id) {
			continue
		}
		if _, missing := e.missingSince[id]; missing {
			e.stoodAside[id] = true
		} else {
			e.makeBrief(id)
		}
	}
}

// makeBrief ends the long windows of the lost starts in a module.
func (e *Engine) makeBrief(moduleID string) {
	for i := range e.unconfirmed[moduleID] {
		e.unconfirmed[moduleID][i].Brief = true
	}
}

// remember adds an attempt. It takes the place of a refused one of its recipe,
// so the lost attempts of a recipe always come before a refused one.
func (e *Engine) remember(moduleID string, a Attempt) {
	list := slices.DeleteFunc(e.unconfirmed[moduleID], func(b Attempt) bool { return !b.Lost && b.RecipeID == a.RecipeID })
	e.unconfirmed[moduleID] = append(list, a)
}

// trim keeps maxAttempts of the module: the refused ones go first.
func (e *Engine) trim(moduleID string) {
	list := e.unconfirmed[moduleID]
	if len(list) <= maxAttempts {
		return
	}
	drop := max(0, slices.IndexFunc(list, func(a Attempt) bool { return !a.Lost }))
	if list[drop].Lost {
		e.alert("attempts:"+moduleID, Decision{Kind: Errors, ModuleID: moduleID, Runs: list[drop].Runs, Text: "too many lost starts in the module, the oldest is forgotten"})
	}
	e.unconfirmed[moduleID] = slices.Delete(list, drop, drop+1)
}

// forget drops the last attempt: nothing came of it.
func (e *Engine) forget(moduleID string) {
	list := e.unconfirmed[moduleID]
	if len(list) <= 1 {
		delete(e.unconfirmed, moduleID)
		return
	}
	e.unconfirmed[moduleID] = list[:len(list)-1]
}

// match finds the lost attempt that may have started a job. It may be as old as
// limit, or older if its module went away: then as old as it could get before
// outOfReach gives it up. For a Brief one there is neither, and for one SeenFree the
// module only gets the pause after a lost reading on top: the call may have been
// executed late, but not hours later. A refused start has started nothing: a job
// after it is the pilot's.
func (e *Engine) match(moduleID, recipeID string, runs int, limit time.Duration, now time.Time) (Attempt, bool) {
	for _, a := range e.unconfirmed[moduleID] {
		if !a.Lost {
			continue
		}
		allowed := limit
		if a.Brief {
			allowed = e.unconfirmedFor()
		} else if a.SeenFree {
			allowed = min(limit, e.unconfirmedFor()+TCalmMax)
		} else if first, missing := e.missingSince[moduleID]; missing {
			allowed = max(limit, first.Sub(a.At)+e.outOfSightFor()+a.Takes)
		}
		if a.RecipeID == recipeID && runs <= a.Runs && now.Sub(a.At) <= allowed {
			return a, true
		}
	}
	return Attempt{}, false
}

// failOthers drops the attempts of a module that got a job by another call: it
// has one job at a time. Only a call that may still be on its way to the game is
// kept, since it can start its job after this one.
func (e *Engine) failOthers(moduleID string, now time.Time) {
	e.keepAttempts(moduleID, func(a Attempt) bool { return a.Lost && now.Sub(a.At) < e.Config.HoldFor })
}

func (e *Engine) keepAttempts(moduleID string, keep func(Attempt) bool) {
	list := slices.DeleteFunc(e.unconfirmed[moduleID], func(a Attempt) bool { return !keep(a) })
	e.unconfirmed[moduleID] = list
	if len(list) == 0 {
		delete(e.unconfirmed, moduleID)
	}
}

// confirm takes a job over as the one an attempt has started. It returns the
// runs of the job.
func (e *Engine) confirm(moduleID string, a Attempt, jobID, recipe string, runs int) int {
	if runs < 1 {
		runs = a.Runs
	}
	e.own[moduleID] = jobID
	e.keepAttempts(moduleID, func(b Attempt) bool { return a != b })
	e.failOthers(moduleID, e.now())
	e.failures["start_job"] = 0
	e.answered("start_job")
	e.started[a.RecipeID] += runs
	e.take(moduleID, a.RecipeID, runs)
	e.emit(Decision{Kind: Started, ModuleID: moduleID, Recipe: recipe, RecipeID: a.RecipeID, Runs: runs, Text: "started, as the state of the module shows"})
	return runs
}

// take counts started runs off the steps of a recipe. A plan made since the
// attempt may have moved them to other modules.
func (e *Engine) take(moduleID, recipeID string, runs int) {
	for _, here := range []bool{true, false} {
		for _, s := range e.steps {
			if s.RecipeID == recipeID && (s.ModuleID == moduleID) == here {
				n := min(runs, s.left)
				s.left -= n
				runs -= n
				// Such a job takes its input at once, so a plan made after it has the work
				// off already: only a new one tells what is left.
				e.replanDue = e.replanDue || s.Refine && n > 0
			}
		}
	}
	if known := e.memos[stepKey{moduleID, recipeID}]; known != nil {
		*known = memo{}
	}
}

// expire drops the attempts that are too old to start a job any more. A lost one
// stays until enough readings have shown its module free, and in a missing module
// it is left to outOfReach: nobody can see whether it has started one.
func (e *Engine) expire(now time.Time) {
	for id := range e.unconfirmed {
		_, missing := e.missingSince[id]
		e.keepAttempts(id, func(a Attempt) bool {
			return a.Lost && (missing || a.free < e.goneAfter()) || now.Sub(a.At) <= e.unconfirmedFor()
		})
	}
}

// readFree counts a reading that shows the module without a job.
func (e *Engine) readFree(moduleID string, now time.Time) {
	if !e.counts {
		return
	}
	list := e.unconfirmed[moduleID]
	for i := range list {
		if now.Sub(list[i].At) >= e.Config.HoldFor {
			list[i].free++
			list[i].SeenFree = list[i].SeenFree || list[i].free >= e.goneAfter()
		}
	}
}

// inDoubt is the latest end of the hold for a lost start whose module is listed,
// if the readings go on to show it free.
func (e *Engine) inDoubt(a Attempt, now time.Time) time.Time {
	until := a.At.Add(e.Config.HoldFor)
	if until.Before(now) {
		until = now
	}
	until = until.Add(time.Duration(max(0, e.goneAfter()-a.free)) * Tick)
	if limit := a.At.Add(e.unconfirmedFor()); limit.After(until) {
		return limit
	}
	return until
}

// held reports whether the recipe must wait, see holdOf.
func (e *Engine) held(recipeID string, now time.Time) bool {
	_, held := e.holdOf(recipeID, now)
	return held
}

// hold is the reason why a recipe is not started for now, and its latest end.
type hold struct {
	until time.Time
	why   string
}

// holdOf returns what keeps the recipe from being started, in any module. A lost
// start of it may still turn up: the same work must not start again until GoneAfter
// readings in a row have shown its module free, as for a known job, and a plan was
// made after it, and not before HoldFor has passed. Or a job of it is in no reading,
// and the planner cannot count on it because its output is not known.
func (e *Engine) holdOf(recipeID string, now time.Time) (longest hold, held bool) {
	add := func(h hold) {
		if !held || h.until.After(longest.until) {
			longest, held = h, true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(e.unconfirmed)) {
		for _, a := range e.unconfirmed[id] {
			if a.Lost && a.RecipeID == recipeID && (now.Sub(a.At) < e.Config.HoldFor || a.free < e.goneAfter() || !e.made.After(a.At)) {
				h := hold{e.inDoubt(a, now), "its start in module " + id + " brought no answer"}
				if first, missing := e.missingSince[id]; missing {
					h = hold{first.Add(e.outOfSightFor() + a.Takes), h.why + ", and the module is out of sight"}
				}
				add(h)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(e.jobs)) {
		known := e.jobs[id]
		first, missing := e.missingSince[id]
		lacking := e.lacking[id]
		if known.GivenUp || !missing && lacking == 0 {
			continue
		}
		if job, counted := readEntry(known.Entry); counted || job.RecipeID != recipeID {
			continue
		}
		h := hold{e.jobEnd(known, first), "a job of it in module " + id + " is out of sight, and its output is not known"}
		if !missing {
			h.until = now.Add(time.Duration(e.goneAfter()-lacking) * Tick)
		}
		add(h)
	}
	return longest, held
}

// stamp writes a time for the pilot. The clock of the game shows UTC.
func stamp(at time.Time) string { return at.UTC().Format("2006-01-02 15:04") + " UTC" }

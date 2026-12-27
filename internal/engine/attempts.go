package engine

import (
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
	Runs     int
	At       time.Time
	// WithItems: the call named the stacks to use.
	WithItems bool
	// Lost: the game did not say what became of the start. Otherwise it refused.
	Lost bool

	free int // readings of the free module in a row since then
}

func (e *Engine) unconfirmedFor() time.Duration {
	if e.Config.UnconfirmedFor > 0 {
		return max(e.Config.UnconfirmedFor, e.Config.HoldFor)
	}
	return max(DefaultUnconfirmedFor, e.Config.HoldFor)
}

// settleFor is how old a lost attempt may be to have started a job that is seen
// now. While the engine was off, or ran without a reading, nobody could see the
// job earlier. While it was idle, or the module excluded, the pilot may have
// started one by hand.
func (e *Engine) settleFor(moduleID string, now time.Time) time.Duration {
	blind := !e.readAt.IsZero() && now.Sub(e.readAt) > e.unconfirmedFor() && !e.wasIdle && !e.wasExcluded[moduleID]
	if e.restored || blind {
		return max(restoredFor, e.unconfirmedFor())
	}
	return e.unconfirmedFor()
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

// match finds the attempt that may have started a job. Only a lost one may be
// as old as limit.
func (e *Engine) match(moduleID, recipeID string, runs int, limit time.Duration, now time.Time) (Attempt, bool) {
	for _, a := range e.unconfirmed[moduleID] {
		if !a.Lost {
			limit = min(limit, e.unconfirmedFor())
		}
		if a.RecipeID == recipeID && runs <= a.Runs && now.Sub(a.At) <= limit {
			return a, true
		}
	}
	return Attempt{}, false
}

// confirm takes a job over as the one an attempt has started. The module had
// one job only, so its other attempts have failed.
func (e *Engine) confirm(moduleID string, a Attempt, jobID, recipe string, runs int) {
	if runs < 1 {
		runs = a.Runs
	}
	e.own[moduleID] = jobID
	delete(e.unconfirmed, moduleID)
	e.failures["start_job"] = 0
	e.answered("start_job")
	e.started[a.RecipeID] += runs
	if known := e.memos[stepKey{moduleID, a.RecipeID}]; known != nil && known.noItems && !a.WithItems {
		known.bare = true
	}
	e.take(moduleID, a.RecipeID, runs)
	e.emit(Decision{Kind: Started, ModuleID: moduleID, Recipe: recipe, Runs: runs, Text: "started, as the state of the module shows"})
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
			}
		}
	}
	if known := e.memos[stepKey{moduleID, recipeID}]; known != nil {
		*known = memo{noItems: known.noItems, bare: known.bare}
	}
}

// expire drops the attempts that are too old to start a job any more.
func (e *Engine) expire(now time.Time) {
	for id, list := range e.unconfirmed {
		list = slices.DeleteFunc(list, func(a Attempt) bool { return now.Sub(a.At) > e.unconfirmedFor() })
		e.unconfirmed[id] = list
		if len(list) == 0 {
			delete(e.unconfirmed, id)
		}
	}
}

// held reports whether a lost start of the recipe may still turn up. The same
// work must not start again, in any module, until its module was read as free
// twice and a plan was made after it, and not before HoldFor has passed.
func (e *Engine) held(recipeID string, now time.Time) bool {
	for _, list := range e.unconfirmed {
		for _, a := range list {
			if a.Lost && a.RecipeID == recipeID && (now.Sub(a.At) < e.Config.HoldFor || a.free < 2 || !e.made.After(a.At)) {
				return true
			}
		}
	}
	return false
}

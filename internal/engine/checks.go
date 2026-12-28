package engine

import (
	"slices"
	"time"
)

func (e *Engine) maxChecksPerTick() int {
	if e.Config.MaxChecksPerTick > 0 {
		return e.Config.MaxChecksPerTick
	}
	return DefaultMaxChecksPerTick
}

// valid reports whether the answer of list_recipes still holds for s. To start a step
// that is to leave some of its input takes one of this tick: the pilot may have taken
// input out, and the game would not refuse to go below the level.
func (e *Engine) valid(c check, s *step, now time.Time) bool {
	if s.Keep > 0 && c.covers(s) > 0 && !c.at.Equal(now) {
		return false
	}
	if c.corrected && now.Sub(c.at) >= TAct {
		return false
	}
	return c.cargoVersion == e.cargoVersion && now.Sub(c.at) < TRecheck
}

// ready reports whether a job may be started in m, as far as its state goes.
func (e *Engine) ready(m module) bool {
	return !e.allowed.bars(m.ID) && e.lacking[m.ID] == 0 && m.Job == nil && m.Online
}

// resting reports whether the step waits after a refusal.
func (e *Engine) resting(s *step, now time.Time) bool {
	known := e.memos[s.key()]
	return known != nil && now.Before(known.rest)
}

// grantChecks picks the checks this tick may make: those that were asked for
// longest ago, and in the order of the plan among equals. So every waiting step
// gets its turn, in whatever module it is.
func (e *Engine) grantChecks(modules []module, now time.Time) {
	clear(e.granted)
	due := e.dueChecks(modules, now)
	for _, key := range due[:min(len(due), e.maxChecksPerTick())] {
		e.granted[key] = true
	}
}

// dueChecks lists the checks that the steps for the modules wait for, those that were
// asked for longest ago first.
func (e *Engine) dueChecks(modules []module, now time.Time) (due []checkKey) {
	for _, s := range e.steps {
		i := slices.IndexFunc(modules, func(m module) bool { return m.ID == s.ModuleID })
		if i < 0 || s.left <= 0 || !e.ready(modules[i]) || e.resting(s, now) || e.held(s.RecipeID, now) {
			continue
		}
		if budget, ok := e.budget[s.RecipeID]; !ok || budget <= e.started[s.RecipeID] {
			continue
		}
		key := checkKey{modules[i].Name, s.RecipeID}
		if c, ok := e.checks[key]; (!ok || !e.valid(c, s, now)) && !slices.Contains(due, key) {
			due = append(due, key)
		}
	}
	e.oldestFirst(due)
	return due
}

func (e *Engine) oldestFirst(keys []checkKey) {
	slices.SortStableFunc(keys, func(a, b checkKey) int { return e.checksAsked[a].Compare(e.checksAsked[b]) })
}

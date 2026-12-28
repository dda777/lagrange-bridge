package engine

import (
	"maps"
	"math"
	"slices"
)

const (
	// DefaultBudgetFactor and DefaultBudgetSlack: see Config.
	DefaultBudgetFactor = 1.5
	DefaultBudgetSlack  = 1
)

// setBudget limits the runs of the recipes of a new plan. The first complete
// plan of a goal decides, later ones only add recipes. An incomplete plan starts jobs
// as well, so until there is a complete one its recipes get a provisional limit.
//
// If the pilot asks to go on when the budget of a recipe is used up, the next plan with
// that recipe may start its runs in full once more, whether it is complete or not:
// a queue that lacks some material may lack it for days. That is once for each word of the
// pilot: the first complete plan does not raise such a budget again.
func (e *Engine) setBudget() {
	factor, slack := e.Config.BudgetFactor, e.Config.BudgetSlack
	if factor <= 0 {
		factor = DefaultBudgetFactor
	}
	if slack <= 0 {
		slack = DefaultBudgetSlack
	}
	planned := map[string]int{}
	for _, s := range e.steps {
		planned[s.RecipeID] += s.left
	}
	final := !e.incomplete && !e.budgetSet
	if !e.incomplete {
		for id := range e.rearmed {
			planned[id] += 0
		}
	}
	for id, runs := range planned {
		old, ok := e.budget[id]
		more := e.rearmed[id]
		if ok && !more && (!final || e.raised[id]) {
			continue
		}
		// The plan holds what is left to do, without the runs started already.
		e.budget[id] = e.started[id] + int(math.Ceil(float64(runs)*factor)) + slack
		if more {
			e.budget[id] = max(old, e.budget[id])
			e.raised[id] = true
		}
		delete(e.rearmed, id)
		e.unspend(id)
	}
	e.budgetSet = e.budgetSet || final
	if !e.incomplete {
		clear(e.rearmed)
	}
}

// unspend is called when the recipe may go on. It ends the stop, if there was one.
func (e *Engine) unspend(recipeID string) {
	if e.waits[recipeID] {
		name := e.exhausted[recipeID]
		e.emit(Decision{Kind: WaitingOver, Reason: ReasonBudget, Recipe: name, RecipeID: recipeID, Text: e.Called(recipeID, name) + " waits for you no more"})
	}
	delete(e.spent, recipeID)
	delete(e.exhausted, recipeID)
	delete(e.waits, recipeID)
	delete(e.again, recipeID)
}

// rearm is called when the pilot asks to go on. A recipe with runs left gets no
// more: the pilot was not asked about it.
func (e *Engine) rearm() {
	for _, id := range slices.Sorted(maps.Keys(e.exhausted)) {
		e.rearmed[id] = true
		e.unspend(id)
	}
}

// allowance returns how many more runs of s may start. Without a budget none
// may: the next plan sets it.
func (e *Engine) allowance(s *step) int {
	budget, ok := e.budget[s.RecipeID]
	if !ok {
		return 0
	}
	left := max(0, budget-e.started[s.RecipeID])
	if left == 0 && !e.spent[s.RecipeID] {
		e.spent[s.RecipeID] = true
		e.emit(Decision{Kind: BudgetSpent, ModuleID: s.ModuleID, Recipe: s.Name, RecipeID: s.RecipeID, Runs: budget, Text: "budget for " + e.Called(s.RecipeID, s.Name) + " exhausted"})
	}
	if left == 0 {
		if _, known := e.exhausted[s.RecipeID]; !known {
			e.exhausted[s.RecipeID] = s.Name
		}
		e.reportWaiting()
	}
	return left
}

// reportWaiting says once for each recipe, and again after a restart, that it waits for
// the pilot. A provisional budget does too: the complete plan that would end the stop
// as well may never come. One that the next plan raises does not.
func (e *Engine) reportWaiting() {
	for _, id := range slices.Sorted(maps.Keys(e.exhausted)) {
		if !e.rearmed[id] && (!e.waits[id] || e.again[id]) {
			e.waits[id] = true
			delete(e.again, id)
			name := e.exhausted[id]
			e.emit(Decision{Kind: WaitingPilot, Reason: ReasonBudget, Recipe: name, RecipeID: id, Runs: e.budget[id], Text: e.Called(id, name) + " waits for you to continue: its budget of runs for this goal is used up"})
		}
	}
}

func (e *Engine) clearBudget() {
	for _, id := range slices.Sorted(maps.Keys(e.exhausted)) {
		e.unspend(id)
	}
	clear(e.started)
	clear(e.budget)
	clear(e.spent)
	clear(e.rearmed)
	clear(e.raised)
	e.budgetSet = false
}

package engine

import (
	"math"
	"time"
)

const (
	// DefaultBudgetFactor and DefaultBudgetSlack: see Config.
	DefaultBudgetFactor = 1.5
	DefaultBudgetSlack  = 1
)

// setBudget limits the runs of the recipes of a new plan. The first complete
// plan of a goal decides, later ones only add recipes. An incomplete plan starts
// jobs as well, so until then its recipes get a provisional limit.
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
	for id, runs := range planned {
		if _, ok := e.budget[id]; !ok || final {
			// The plan holds what is left to do, without the runs started already.
			e.budget[id] = e.started[id] + int(math.Ceil(float64(runs)*factor)) + slack
			delete(e.spent, id)
		}
	}
	e.budgetSet = e.budgetSet || final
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
		e.emit(Decision{Kind: BudgetSpent, ModuleID: s.ModuleID, Recipe: s.Name, Runs: budget, Text: "budget for " + s.Name + " exhausted"})
	}
	return left
}

// ResetBudget lets the engine go on after a spent budget: the next plan sets a
// new one. The pilot decides that.
func (e *Engine) ResetBudget() {
	e.init()
	e.clearBudget()
	e.asked = time.Time{}
	e.save()
}

func (e *Engine) clearBudget() {
	clear(e.started)
	clear(e.budget)
	clear(e.spent)
	e.budgetSet = false
}

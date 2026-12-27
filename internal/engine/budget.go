package engine

import "math"

const (
	// DefaultBudgetFactor and DefaultBudgetSlack: see Config.
	DefaultBudgetFactor = 1.5
	DefaultBudgetSlack  = 1
)

// setBudget limits the runs of the recipes of a new plan. The first complete
// plan of a goal decides, later ones only add recipes, unless the pilot asks to
// go on: then the next complete plan is allowed in full once more. An incomplete plan starts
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
	// The pilot asked to go on: every recipe may start one more plan's worth.
	more := !e.incomplete && e.rearm
	if more {
		for id := range e.budget {
			planned[id] += 0
		}
	}
	for id, runs := range planned {
		old, ok := e.budget[id]
		if ok && !final && !more {
			continue
		}
		// The plan holds what is left to do, without the runs started already.
		e.budget[id] = e.started[id] + int(math.Ceil(float64(runs)*factor)) + slack
		if more {
			e.budget[id] = max(old, e.budget[id])
		}
		delete(e.spent, id)
	}
	e.budgetSet = e.budgetSet || final
	e.rearm = e.rearm && !more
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

func (e *Engine) clearBudget() {
	clear(e.started)
	clear(e.budget)
	clear(e.spent)
	e.budgetSet, e.rearm = false, false
}

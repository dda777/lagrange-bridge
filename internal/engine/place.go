package engine

import "slices"

// bars reports whether the pilot keeps the engine out of a module.
func (c Control) bars(moduleID string) bool {
	return c.Excluded[moduleID] || len(c.Only) > 0 && !slices.Contains(c.Only, moduleID)
}

// locate tells by the modules whether the engine is at home, where the pilot let
// it work. When the pilot boards another ship, every module is another one. There
// the plan starts from an empty cargo, and all of the goal would be made again.
// Home follows its modules as they change one by one.
func (e *Engine) locate(modules []module) {
	var here []string
	for _, m := range modules {
		here = append(here, m.ID)
	}
	slices.Sort(here)
	among := func(ids []string) bool {
		return slices.ContainsFunc(here, func(id string) bool { return slices.Contains(ids, id) })
	}
	switch {
	case len(here) == 0 && len(e.home) == 0:
		return
	case len(e.home) == 0 || among(e.home), e.goOn && len(here) > 0 && (len(e.here) == 0 || among(e.here)):
		e.home, e.away = here, false
		e.closeAway()
	case !e.away:
		e.away = true
		e.dropPlan()
		e.resetTimers()
	}
	if len(here) > 0 { // Nothing listed is no place to go on in.
		if e.goOn { // It was asked for another ship than this one.
			e.closeAway()
		}
		e.here, e.goOn = here, false
	}
}

func (e *Engine) reportAway(modules []module) {
	if len(modules) == 0 {
		e.alert("no_modules", Decision{Kind: Stuck, Text: "no module is listed: production waits for the modules to come back"})
		return
	}
	d := Decision{Kind: Stuck, Text: "the modules changed: this looks like another ship; production waits for you to continue or for the old modules to come back"}
	e.alert("away", d)
	if !e.told || e.toldBefore {
		e.told, e.toldBefore = true, false
		d.Kind, d.Reason = WaitingPilot, ReasonAway
		e.emit(d)
	}
}

// closeAway ends the announced stop, if there is one.
func (e *Engine) closeAway() {
	if e.told {
		e.told, e.toldBefore = false, false
		e.emit(Decision{Kind: WaitingOver, Reason: ReasonAway, Text: "production does not wait in another ship any more"})
	}
}

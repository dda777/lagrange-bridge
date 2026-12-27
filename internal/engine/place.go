package engine

import "slices"

// maxShips is how many ships are told apart.
const maxShips = 20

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
		clear(e.letGo) // It was for the ship that was home.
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

// join keeps the modules of a reading together as those of one ship. list_industry
// does not name the ship, so this is all there is to tell two of them apart: modules
// that were in one reading, or are linked by a chain of readings, are in the same one.
// So is a module that has shown the very job now in another: it got another id.
func (e *Engine) join(modules []module) {
	var ids []string
	for _, m := range modules {
		ids = append(ids, m.ID)
		for id, known := range e.jobs {
			if m.Job != nil && m.Job.ID != "" && known.JobID == m.Job.ID {
				ids = append(ids, id)
			}
		}
	}
	e.joinIDs(ids)
}

func (e *Engine) joinIDs(ids []string) {
	if len(ids) == 0 {
		return
	}
	at := len(e.ships)
	var rest [][]string
	for i, ship := range e.ships {
		if slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(ship, id) }) {
			at = min(at, i)
			ids = append(ids, ship...)
		} else {
			rest = append(rest, ship)
		}
	}
	slices.Sort(ids)
	e.ships = slices.Insert(rest, at, slices.Compact(ids))
	if len(e.ships) > maxShips { // The oldest goes, but home.
		at = slices.IndexFunc(e.ships, func(ship []string) bool { return !e.isHome(ship) })
		e.ships = slices.Delete(e.ships, at, at+1)
	}
}

func (e *Engine) isHome(ship []string) bool {
	return slices.ContainsFunc(ship, func(id string) bool { return slices.Contains(e.home, id) })
}

// inAnotherShip reports whether the module was read, but never together with those of
// home. If in doubt it is not.
func (e *Engine) inAnotherShip(moduleID string) bool {
	return slices.ContainsFunc(e.ships, e.isHome) && slices.ContainsFunc(e.ships, func(ship []string) bool {
		return slices.Contains(ship, moduleID) && !e.isHome(ship)
	})
}

// letGoOthers is called when the pilot asks to go on at home. The work is done from the
// cargo of this ship, so a job that is not ours in another one is not waited for any
// longer, see outOfReach. One of ours is: it is the work of this goal. Seeing the job
// again, or leaving home, undoes it.
func (e *Engine) letGoOthers() {
	for id, known := range e.jobs {
		if known.foreign && e.inAnotherShip(id) {
			e.letGo[id] = true
		}
	}
}

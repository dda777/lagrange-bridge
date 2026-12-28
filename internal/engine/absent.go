package engine

import "encoding/json"

func (e *Engine) goneAfter() int {
	if e.Config.GoneAfter > 0 {
		return e.Config.GoneAfter
	}
	return DefaultGoneAfter
}

// absent is called when the module is listed without a job. It reports whether a
// known job is still counted on in it: a reading may lack a job that is there in the
// next one. That it is finished, or should be by now, makes no difference: it may
// not be collected, or it was paused while nobody looked.
func (e *Engine) absent(moduleID string) bool {
	known, ok := e.jobs[moduleID]
	if !ok || known.GivenUp {
		return false
	}
	if e.countReading(e.lacking, moduleID); e.lacking[moduleID] < e.goneAfter() {
		return true
	}
	e.replanDue = true
	return false
}

// withJob puts the job we count on into the entry of a module that lacks it.
func (e *Engine) withJob(entry map[string]json.RawMessage, moduleID string) (map[string]json.RawMessage, error) {
	if e.lacking[moduleID] == 0 {
		return entry, nil
	}
	return e.kept(moduleID)
}

// kept returns the entry for the planner of a known job that no reading shows.
func (e *Engine) kept(moduleID string) (entry map[string]json.RawMessage, err error) {
	raw := e.jobs[moduleID].Entry
	if job, counted := readEntry(raw); !counted {
		e.uncounted[moduleID] = job
	}
	err = json.Unmarshal(raw, &entry)
	return entry, err
}

// correct takes the work of a job off the plan that could not count on it, once
// the module is there again: until then its recipe was held.
func (e *Engine) correct(moduleID string) {
	if job, ok := e.uncounted[moduleID]; ok {
		delete(e.uncounted, moduleID)
		e.take(moduleID, job.RecipeID, job.Runs)
		e.replanDue = true
	}
}

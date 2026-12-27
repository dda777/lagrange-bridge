package engine

import (
	"encoding/json"
	"time"
)

func (e *Engine) goneAfter() int {
	if e.Config.GoneAfter > 0 {
		return e.Config.GoneAfter
	}
	return DefaultGoneAfter
}

// absent is called when the module is listed without a job. It reports whether a
// job of ours is still counted on in it: a reading may lack an unfinished job
// that is there in the next one. A finished one was collected by somebody.
func (e *Engine) absent(moduleID string, now time.Time) bool {
	known, ok := e.jobs[moduleID]
	if !ok || known.GivenUp || e.lacking[moduleID] == 0 && e.over(moduleID, known, now) {
		return false
	}
	if e.lacking[moduleID]++; e.lacking[moduleID] < e.goneAfter() {
		return true
	}
	e.replanDue = true
	return false
}

// over reports whether the job is known to be finished. That of a job not read
// yet, or paused, is not known.
func (e *Engine) over(moduleID string, known KnownJob, now time.Time) bool {
	if !known.Read || known.State == jobPaused {
		return false
	}
	due := known.Due.Add(dueDrift)
	if was, ok := e.seen[moduleID]; ok && was.ID == known.JobID {
		due = was.due()
	}
	return known.State == jobReady || !now.Before(due)
}

// withJob puts the job we count on into the entry of a module that lacks it.
func (e *Engine) withJob(entry map[string]json.RawMessage, moduleID string) (map[string]json.RawMessage, error) {
	if e.lacking[moduleID] == 0 {
		return entry, nil
	}
	return e.kept(moduleID)
}

// kept returns the entry for the planner of a job of ours that no reading shows.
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

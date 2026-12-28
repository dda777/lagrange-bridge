package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/dda777/lagrange-bridge/internal/observe"
)

// Job states of the game the engine looks at.
const (
	jobRunning = "running"
	jobReady   = "ready"
	jobPaused  = "paused"
)

// module adds to observe.Module what only the engine needs.
type module struct {
	observe.Module
	raw          json.RawMessage // the id as the game spelled it
	entry        json.RawMessage // all of the module
	startedByYou bool
	left         time.Duration
}

// seenJob is a job at a moment.
type seenJob struct {
	observe.Job
	at   time.Time
	left time.Duration
}

func (j seenJob) due() time.Time { return j.at.Add(j.left) }

func (e *Engine) readIndustry(ctx context.Context) (json.RawMessage, []module, error) {
	r := e.call(ctx, "list_industry", nil)
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if r.outcome != executed {
		return nil, nil, fmt.Errorf("list_industry: %s", r.reason)
	}
	modules, err := parseModules(r.reply.Raw)
	return r.reply.Raw, modules, err
}

func parseModules(raw json.RawMessage) ([]module, error) {
	parsed, err := observe.ParseIndustry(raw)
	if err != nil {
		return nil, err
	}
	var extra struct {
		Modules []struct {
			ID  json.RawMessage `json:"module_id"`
			Job struct {
				StartedByYou bool    `json:"started_by_you"`
				SecondsLeft  float64 `json:"seconds_left"`
			} `json:"job"`
		} `json:"modules"`
	}
	if err := json.Unmarshal(raw, &extra); err != nil {
		return nil, errors.New("list_industry: a job is not readable")
	}
	var entries struct {
		Modules []json.RawMessage `json:"modules"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	modules := make([]module, len(parsed))
	for i, m := range parsed {
		x := extra.Modules[i]
		modules[i] = module{Module: m, raw: x.ID, entry: entries.Modules[i], startedByYou: x.Job.StartedByYou, left: time.Duration(x.Job.SecondsLeft * float64(time.Second))}
	}
	return modules, nil
}

// forPlanner returns the reply of list_industry for the planner. A free module
// the engine is kept out of is left out. The planner counts on the output of every
// known job, ours or not, listed or not, so those stay; but if the module is barred
// or not listed, without a name, by which the planner would find work for it.
func (e *Engine) forPlanner(industry json.RawMessage) (json.RawMessage, error) {
	var reply map[string]json.RawMessage
	var modules []map[string]json.RawMessage
	if err := json.Unmarshal(industry, &reply); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(reply["modules"], &modules); err != nil {
		return nil, err
	}
	clear(e.uncounted)
	noName := json.RawMessage(`""`)
	listed := map[string]bool{}
	kept := []map[string]json.RawMessage{}
	for _, m := range modules {
		id, _ := idText(m["module_id"])
		listed[id] = true
		m, err := e.withJob(m, id)
		if err != nil {
			return nil, err
		}
		if e.allowed.bars(id) {
			if job := m["job"]; len(job) == 0 || string(job) == "null" {
				continue
			}
			m["name"] = noName
		}
		kept = append(kept, m)
	}
	for _, id := range e.outOfSight(func(id string) bool { return listed[id] }) {
		m, err := e.kept(id)
		if err != nil {
			return nil, err
		}
		m["name"] = noName
		kept = append(kept, m)
	}
	list, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	reply["modules"] = list
	return json.Marshal(reply)
}

// account compares the reading with what is known: a job that is gone was
// collected, a new one is either a start that brought no answer or foreign. Every
// job is kept in jobs, ours or not: while a later reading lacks it or its module, its
// work is being done all the same.
func (e *Engine) account(modules []module, now time.Time) {
	for _, m := range modules {
		if m.Job == nil && e.absent(m.ID) {
			delete(e.free, m.ID)
			delete(e.startable, m.ID)
			continue
		}
		delete(e.lacking, m.ID)
		e.correct(m.ID)
		if was, ok := e.seen[m.ID]; ok && (m.Job == nil || m.Job.ID != was.ID) {
			e.gone(m.ID, was, now)
		}
		if m.Job == nil {
			delete(e.jobs, m.ID)
			e.readFree(m.ID, now)
			continue
		}
		delete(e.free, m.ID)
		delete(e.startable, m.ID)
		e.learnProduct(m)
		if !e.owns(m) {
			e.meet(m, now)
		} else if _, kept := e.jobs[m.ID]; !kept {
			// It counted as gone, and the plan may have its work in it again.
			e.take(m.ID, m.Job.RecipeID, m.Job.Runs)
			e.replanDue = true
		}
		// Also while away: home follows its modules, so one of the same ship that
		// comes back after all others may look like another ship.
		e.know(m, !e.owns(m), now)
		e.failOthers(m.ID, now)
		e.seen[m.ID] = seenJob{Job: *m.Job, at: now, left: m.left}
	}
	// The wait for room ends with the job.
	maps.DeleteFunc(e.noRoom, func(id string, n NoRoom) bool { return e.jobs[id].JobID != n.JobID })
	e.missing(modules, now)
	e.expire(now)
	e.observed, e.restored = true, false
}

// owns reports whether the job in m was started, or adopted, by the engine.
func (e *Engine) owns(m module) bool {
	return m.Job != nil && m.Job.ID != "" && e.own[m.ID] == m.Job.ID
}

// meet decides whose job it is.
func (e *Engine) meet(m module, now time.Time) {
	job := m.Job
	a, tried := e.match(m.ID, job.RecipeID, job.Runs, e.settleFor(m.ID), now)
	known, ok := e.jobs[m.ID]
	switch {
	case job.ID == "" || !m.startedByYou:
	case ok && !known.foreign && known.JobID == job.ID: // It was given up while its module was away.
		e.own[m.ID] = job.ID
		// The plan may have its work in it again.
		e.take(m.ID, job.RecipeID, job.Runs)
		e.replanDue = true
		return
	case tried:
		e.confirm(m.ID, a, job.ID, job.Recipe, job.Runs)
		return
	case !e.observed && e.Config.AdoptRunning && !e.away:
		e.own[m.ID] = job.ID
		return
	}
	e.countOn(m.ID, *job)
	if e.allowed.bars(m.ID) {
		return
	}
	e.disown(m.ID, *job, "this job was not started by this engine, perhaps by hand: it is left alone")
}

// countOn takes the work of a job that is not ours off the plan in use, once, if
// that was made without the job: it has the same work in it, whoever has started
// the job. What counts is the reading the plan was made from, not the last one: that
// one may have lacked the job, or its module.
func (e *Engine) countOn(moduleID string, job observe.Job) {
	// Without an id, any reading that lacked it makes it another job.
	_, shown := e.seen[moduleID]
	if id, ok := e.counted[moduleID]; ok && id == job.ID && (id != "" || shown) {
		return
	}
	e.counted[moduleID] = job.ID
	e.take(moduleID, job.RecipeID, job.Runs)
	e.replanDue = true
}

// disown reports a foreign job, once.
func (e *Engine) disown(moduleID string, job observe.Job, text string) {
	if id, ok := e.foreign[moduleID]; ok && id == job.ID {
		return
	}
	e.foreign[moduleID] = job.ID
	e.replanDue = true
	e.alert("foreign:"+moduleID, Decision{Kind: ForeignJob, ModuleID: moduleID, Recipe: job.Recipe, RecipeID: job.RecipeID, Runs: job.Runs, Text: text})
}

// gone handles a job that is no longer in its module.
func (e *Engine) gone(moduleID string, was seenJob, now time.Time) {
	delete(e.seen, moduleID)
	e.cargoVersion++
	switch {
	case was.ID == "" || e.own[moduleID] != was.ID:
	case was.State == jobReady || was.State != jobPaused && !now.Before(was.due()):
		if e.lostCollect[moduleID] == was.ID {
			e.answered("collect_output")
		}
		e.reportCollected(moduleID, was, "the output is no longer in the module")
	default:
		// Cancelled, it seems: its runs are still to be done.
		e.replanDue = true
	}
}

func (e *Engine) reportCollected(moduleID string, job seenJob, text string) {
	if e.collected[moduleID] == job.ID {
		return
	}
	e.collected[moduleID] = job.ID
	e.emit(Decision{Kind: Collected, ModuleID: moduleID, Recipe: job.Recipe, RecipeID: job.RecipeID, Runs: job.Runs, Text: text})
}

// collect takes the output of a finished job of the engine. It reports whether
// the module is free now.
func (e *Engine) collect(ctx context.Context, m module, now time.Time) bool {
	r := e.act(ctx, m.ID, "collect_output", map[string]json.RawMessage{"module_id": m.raw}, nil)
	if r.outcome == unknown {
		e.lostCollect[m.ID] = m.Job.ID
	}
	// nothing_made: an earlier call without an answer has done it.
	if r.outcome == executed || r.outcome == refused && r.reason == "nothing_made" {
		job := e.seen[m.ID]
		delete(e.seen, m.ID)
		delete(e.jobs, m.ID)
		delete(e.noRoom, m.ID)
		e.cargoVersion++
		e.reportCollected(m.ID, job, "output collected")
		return true
	}
	if r.outcome == refused && r.reason == "not_yours" {
		delete(e.own, m.ID)
		if known, ok := e.jobs[m.ID]; ok {
			known.foreign = true
			e.jobs[m.ID] = known
		}
		e.disown(m.ID, *m.Job, "the game does not let this job be collected ("+r.reason+"): it counts as not started by this engine and is left alone")
		return false
	}
	if r.outcome == refused && r.reason == unknownModule {
		e.outOfReach(m.ID, now, true)
	}
	switch {
	case r.outcome == refused && cargoFull(r.reply):
		e.outOfRoom(ctx, m, r.reply)
	case r.outcome == refused:
		e.collectAfter[m.ID] = now.Add(TRecheck)
	}
	return false
}

// watchHidden reports the finished jobs of the engine in excluded modules.
func (e *Engine) watchHidden(modules []module) {
	for _, m := range modules {
		if e.allowed.bars(m.ID) && e.owns(m) && m.Job.State == jobReady {
			e.alert("hidden:"+m.ID, Decision{Kind: Stuck, Reason: ReasonExcluded, ModuleID: m.ID, Recipe: m.Job.Recipe, RecipeID: m.Job.RecipeID, Runs: m.Job.Runs, Text: "a finished job waits in a module the bridge leaves alone: allow the module or collect it by hand"})
		}
	}
}

// watch reports the engine's jobs that are paused or long overdue.
func (e *Engine) watch(modules []module, now time.Time) {
	e.watchHidden(modules)
	for _, m := range modules {
		if e.allowed.bars(m.ID) || !e.owns(m) {
			delete(e.watched, m.ID)
			continue
		}
		first, ok := e.watched[m.ID]
		if !ok || first.ID != m.Job.ID {
			first = seenJob{Job: *m.Job, at: now, left: m.left}
			e.watched[m.ID] = first
		}
		d := Decision{Kind: Stuck, ModuleID: m.ID, Recipe: m.Job.Recipe, RecipeID: m.Job.RecipeID, Runs: m.Job.Runs}
		switch over := now.Sub(first.due()); {
		case m.Job.State == jobPaused:
			d.Text = "the job is paused"
			e.alert("paused:"+m.ID, d)
		case over > TStuck && !e.waitsForRoom(m): // Why it waits was told already.
			d.Text = fmt.Sprintf("the job is %d min overdue", int(over.Minutes()))
			e.alert("stuck:"+m.ID, d)
		}
	}
}

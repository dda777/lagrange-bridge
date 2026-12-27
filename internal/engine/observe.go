package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dda777/lagrange-bridge/internal/observe"
)

// Job states of the game the engine looks at.
const (
	jobReady  = "ready"
	jobPaused = "paused"
)

// module adds to observe.Module what only the engine needs.
type module struct {
	observe.Module
	raw          json.RawMessage // the id as the game spelled it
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

// unconfirmed is a start_job that brought no answer.
type unconfirmed struct {
	recipeID string
	runs     int
	at       time.Time
}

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
	modules := make([]module, len(parsed))
	for i, m := range parsed {
		x := extra.Modules[i]
		modules[i] = module{Module: m, raw: x.ID, startedByYou: x.Job.StartedByYou, left: time.Duration(x.Job.SecondsLeft * float64(time.Second))}
	}
	return modules, nil
}

// withoutExcluded returns the reply of list_industry for the planner. A free
// excluded module is left out. One with a job stays, since the planner counts on
// the output of the job, but without its name, by which the planner would find
// work for it.
func withoutExcluded(industry json.RawMessage, excluded map[string]bool) (json.RawMessage, error) {
	if len(excluded) == 0 {
		return industry, nil
	}
	var reply map[string]json.RawMessage
	var modules []map[string]json.RawMessage
	if err := json.Unmarshal(industry, &reply); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(reply["modules"], &modules); err != nil {
		return nil, err
	}
	kept := []map[string]json.RawMessage{}
	for _, m := range modules {
		if id, _ := idText(m["module_id"]); excluded[id] {
			if job := m["job"]; len(job) == 0 || string(job) == "null" {
				continue
			}
			m["name"] = json.RawMessage(`""`)
		}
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
// collected, a new one is either a start that brought no answer or foreign.
func (e *Engine) account(modules []module, now time.Time) {
	for _, m := range modules {
		if e.excluded[m.ID] {
			delete(e.seen, m.ID)
			continue
		}
		if was, ok := e.seen[m.ID]; ok && (m.Job == nil || m.Job.ID != was.ID) {
			e.gone(m.ID, was, now)
		}
		if m.Job == nil {
			// Free for so long after the attempt: that start did not happen.
			if u, ok := e.unconfirmed[m.ID]; ok && now.Sub(u.at) > TRecheck {
				delete(e.unconfirmed, m.ID)
			}
			continue
		}
		if !e.owns(m) {
			e.meet(m)
		}
		e.seen[m.ID] = seenJob{Job: *m.Job, at: now, left: m.left}
	}
	e.observed = true
}

// owns reports whether the job in m was started, or adopted, by the engine.
func (e *Engine) owns(m module) bool {
	return m.Job != nil && m.Job.ID != "" && e.own[m.ID] == m.Job.ID
}

// meet decides whose job it is.
func (e *Engine) meet(m module) {
	job := m.Job
	u, tried := e.unconfirmed[m.ID]
	delete(e.unconfirmed, m.ID)
	switch {
	case job.ID == "" || !m.startedByYou:
	case tried && u.recipeID == job.RecipeID && job.Runs <= u.runs:
		e.own[m.ID] = job.ID
		for _, s := range e.steps {
			if s.ModuleID == m.ID && s.RecipeID == job.RecipeID && s.left > 0 {
				e.settle(s, job.Runs)
				break
			}
		}
		e.emit(Decision{Kind: Started, ModuleID: m.ID, Recipe: job.Recipe, Runs: job.Runs, Text: "started, as the state of the module shows"})
		return
	case !e.observed && e.Config.AdoptRunning:
		e.own[m.ID] = job.ID
		return
	}
	if id, ok := e.foreign[m.ID]; ok && id == job.ID {
		return
	}
	e.foreign[m.ID] = job.ID
	e.replanDue = true
	e.emit(Decision{Kind: ForeignJob, ModuleID: m.ID, Recipe: job.Recipe, Runs: job.Runs, Text: "this job was not started by the bridge, it is left alone"})
}

// gone handles a job that is no longer in its module.
func (e *Engine) gone(moduleID string, was seenJob, now time.Time) {
	delete(e.seen, moduleID)
	e.cargoVersion++
	switch {
	case was.ID == "" || e.own[moduleID] != was.ID:
	case was.State == jobReady || !now.Before(was.due()):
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
	e.emit(Decision{Kind: Collected, ModuleID: moduleID, Recipe: job.Recipe, Runs: job.Runs, Text: text})
}

// collect takes the output of a finished job of the engine. It reports whether
// the module is free now.
func (e *Engine) collect(ctx context.Context, m module, now time.Time) bool {
	r := e.act(ctx, "collect_output", map[string]json.RawMessage{"module_id": m.raw})
	// nothing_made: an earlier call without an answer has done it.
	if r.outcome == executed || r.outcome == refused && r.reason == "nothing_made" {
		job := e.seen[m.ID]
		delete(e.seen, m.ID)
		e.cargoVersion++
		e.reportCollected(m.ID, job, "output collected")
		return true
	}
	if r.outcome == refused {
		e.collectAfter[m.ID] = now.Add(TRecheck)
		if bytes.Contains(r.reply.Raw, []byte("DestinationFull")) {
			e.alert("cargo_full", Decision{Kind: CargoFull, ModuleID: m.ID, Recipe: m.Job.Recipe, Runs: m.Job.Runs, Text: "the cargo is full, the output stays in the module"})
		}
	}
	return false
}

// watch reports the engine's jobs that are paused or long overdue.
func (e *Engine) watch(modules []module, now time.Time) {
	for _, m := range modules {
		if e.excluded[m.ID] || !e.owns(m) {
			delete(e.watched, m.ID)
			continue
		}
		first, ok := e.watched[m.ID]
		if !ok || first.ID != m.Job.ID {
			first = seenJob{Job: *m.Job, at: now, left: m.left}
			e.watched[m.ID] = first
		}
		d := Decision{Kind: Stuck, ModuleID: m.ID, Recipe: m.Job.Recipe, Runs: m.Job.Runs}
		switch over := now.Sub(first.due()); {
		case m.Job.State == jobPaused:
			d.Text = "the job is paused"
			e.alert("paused:"+m.ID, d)
		case over > TStuck:
			d.Text = fmt.Sprintf("the job is %d min overdue", int(over.Minutes()))
			e.alert("stuck:"+m.ID, d)
		}
	}
}

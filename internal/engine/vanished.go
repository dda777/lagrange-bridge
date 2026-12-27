package engine

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/dda777/lagrange-bridge/internal/observe"
)

const (
	// DefaultOutOfSightFor: see Config.
	DefaultOutOfSightFor = 30 * time.Minute
	// DefaultGoneAfter: see Config.
	DefaultGoneAfter = 3
	// dueDrift is the change of a finish time worth saving.
	dueDrift = time.Minute
)

// KnownJob is a job of the engine that is thought to be in its module still. It
// lets the planner count on the job while the module is not listed.
type KnownJob struct {
	JobID string
	State string
	// Entry is the module in list_industry when the job was read last. Until the
	// first reading it is made up from the recipe.
	Entry json.RawMessage
	Read  bool
	// Due is when the job is finished, or was. While that is not known, it is the
	// time of the reading.
	Due time.Time
	// GivenUp: the module stayed away for too long. The job is not counted on
	// any more, but it is recognized if it turns up.
	GivenUp bool
}

// output is a product of one run.
type output struct {
	Name   string          `json:"name"`
	TypeID json.RawMessage `json:"type_id"`
	PerRun float64         `json:"per_run"`
}

// know keeps the job of ours in m as it was read.
func (e *Engine) know(m module, now time.Time) {
	due := now.Add(m.left)
	old, ok := e.jobs[m.ID]
	if ok = ok && old.JobID == m.Job.ID && old.Read && !old.GivenUp; ok && m.Job.State == jobReady {
		due = old.Due
		if due.After(now) {
			due = now
		}
	}
	if ok && old.State == m.Job.State && due.Sub(old.Due).Abs() <= dueDrift {
		return // Every reading would be saved otherwise.
	}
	e.jobs[m.ID] = KnownJob{JobID: m.Job.ID, State: m.Job.State, Entry: m.entry, Read: true, Due: due}
}

// takes returns how long a job runs, or 0 if list_recipes has not said.
func (e *Engine) takes(m module, recipeID string, runs int) time.Duration {
	c := e.checks[checkKey{m.Name, recipeID}]
	return max(0, time.Duration(float64(runs)*c.runSeconds*float64(time.Second)))
}

// expect keeps a job of ours that was not read yet. takes is 0 if not known.
func (e *Engine) expect(m module, job observe.Job, takes time.Duration, now time.Time) {
	c := e.checks[checkKey{m.Name, job.RecipeID}]
	left := takes
	if left <= 0 {
		left = TStuck // For the planner only.
	}
	type product struct {
		Quantity float64         `json:"quantity"`
		TypeID   json.RawMessage `json:"type_id"`
		TypeName string          `json:"type_name"`
	}
	makes := []product{}
	for _, o := range c.outputs {
		if len(o.TypeID) > 0 {
			makes = append(makes, product{o.PerRun * float64(job.Runs), o.TypeID, o.Name})
		}
	}
	entry, err := json.Marshal(map[string]any{
		"module_id": m.raw, "name": m.Name, "online": true,
		"job": map[string]any{
			"job_id": rawID(job.ID, nil), "recipe": job.Recipe, "recipe_id": rawID(job.RecipeID, nil), "runs": job.Runs,
			"state": jobRunning, "seconds_left": left.Seconds(), "started_by_you": true, "makes": makes,
		},
	})
	if err != nil {
		return // The ids are not numbers: there is no such job.
	}
	e.jobs[m.ID] = KnownJob{JobID: job.ID, State: jobRunning, Entry: entry, Due: now.Add(takes)}
}

func (e *Engine) outOfSightFor() time.Duration {
	if e.Config.OutOfSightFor > 0 {
		return max(e.Config.OutOfSightFor, e.unconfirmedFor())
	}
	return max(DefaultOutOfSightFor, e.unconfirmedFor())
}

// missing follows the modules with work of ours that are not listed.
func (e *Engine) missing(modules []module, now time.Time) {
	for _, m := range modules {
		delete(e.missingSince, m.ID)
	}
	ids := slices.AppendSeq(slices.Collect(maps.Keys(e.jobs)), maps.Keys(e.unconfirmed))
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		if !slices.ContainsFunc(modules, func(m module) bool { return m.ID == id }) {
			e.outOfReach(id, now)
		}
	}
}

// outOfReach is called when a module is not there: it is not listed, or the game does
// not know it. The job of ours in it and the starts without an answer are kept
// for the window, which begins with the first such call, but not before the job
// could have finished: until then its work must not be started again.
func (e *Engine) outOfReach(moduleID string, now time.Time) {
	known, ours := e.jobs[moduleID]
	ours = ours && !known.GivenUp
	attempts := lostOnly(e.unconfirmed[moduleID])
	if !ours && len(attempts) == 0 {
		return
	}
	first, window := since(e.missingSince, moduleID, now), e.outOfSightFor()
	// A lost call may have started its job after the last reading.
	for i := range e.unconfirmed[moduleID] {
		e.unconfirmed[moduleID][i].free = 0
	}
	if ours {
		d := Decision{Kind: Stuck, ModuleID: moduleID}
		if m, err := parseModule(known.Entry); err == nil && m.Job != nil {
			d.Recipe, d.Runs = m.Job.Recipe, m.Job.Runs
		}
		if now.Sub(first) > window && now.Sub(known.Due) > window {
			ours = false
			known.GivenUp = true
			e.jobs[moduleID] = known
			delete(e.own, moduleID)
			delete(e.seen, moduleID)
			e.replanDue = true
			d.Text = fmt.Sprintf("module %s with our job did not come back, the job is given up and its work may be planned again", moduleID)
			e.emit(d)
		} else {
			d.Text = fmt.Sprintf("module %s with our job is no longer listed", moduleID)
			e.alert("vanished:"+moduleID, d)
		}
	}
	over := func(a Attempt) bool { return a.Lost && now.Sub(first) > window+a.Takes }
	for _, a := range attempts {
		if over(a) {
			e.emit(Decision{Kind: Stuck, ModuleID: moduleID, Recipe: a.Recipe, Runs: a.Runs, Text: fmt.Sprintf("module %s did not come back after a start without an answer: whether the job runs is not known, its work may be started again", moduleID)})
		}
	}
	e.keepAttempts(moduleID, func(a Attempt) bool { return !over(a) })
	if !ours && len(lostOnly(e.unconfirmed[moduleID])) == 0 {
		delete(e.missingSince, moduleID)
	}
}

// outOfSight returns the jobs still counted on whose module is not in modules, as
// entries of list_industry.
func (e *Engine) outOfSight(listed func(moduleID string) bool) []json.RawMessage {
	var entries []json.RawMessage
	for _, id := range slices.Sorted(maps.Keys(e.jobs)) {
		if known := e.jobs[id]; !known.GivenUp && !listed(id) {
			entries = append(entries, known.Entry)
		}
	}
	return entries
}

func parseModule(entry json.RawMessage) (module, error) {
	modules, err := parseModules(json.RawMessage(`{"modules":[` + string(entry) + `]}`))
	if err != nil {
		return module{}, err
	}
	return modules[0], nil
}

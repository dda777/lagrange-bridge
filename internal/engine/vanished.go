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
	// vanishedFor is how long after its finish a job of a module that is not
	// listed is still counted on.
	vanishedFor = 30 * time.Minute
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
	// Due is when the job is finished, or was.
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

// expect keeps a job of ours that was not read yet.
func (e *Engine) expect(m module, job observe.Job, now time.Time) {
	c := e.checks[checkKey{m.Name, job.RecipeID}]
	left := time.Duration(float64(job.Runs) * c.runSeconds * float64(time.Second))
	if left <= 0 {
		left = TStuck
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
	e.jobs[m.ID] = KnownJob{JobID: job.ID, State: jobRunning, Entry: entry, Due: now.Add(left)}
}

// missing reports the jobs of ours whose module is not listed and gives up those
// that have been over for long.
func (e *Engine) missing(modules []module, now time.Time) {
	for _, id := range slices.Sorted(maps.Keys(e.jobs)) {
		known := e.jobs[id]
		if known.GivenUp || slices.ContainsFunc(modules, func(m module) bool { return m.ID == id }) {
			continue
		}
		d := Decision{Kind: Stuck, ModuleID: id}
		if m, err := parseModule(known.Entry); err == nil && m.Job != nil {
			d.Recipe, d.Runs = m.Job.Recipe, m.Job.Runs
		}
		if now.Sub(known.Due) <= vanishedFor {
			d.Text = fmt.Sprintf("module %s with our job is no longer listed", id)
			e.alert("vanished:"+id, d)
			continue
		}
		known.GivenUp = true
		e.jobs[id] = known
		delete(e.own, id)
		delete(e.seen, id)
		e.replanDue = true
		d.Text = fmt.Sprintf("module %s with our job did not come back, the job is given up and its work may be planned again", id)
		e.emit(d)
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

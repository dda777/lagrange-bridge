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
	// maxForeign is how many foreign jobs are kept. A module has one at most, so
	// only one after another ship could bring more.
	maxForeign = 100
	// maxForeignWait is the longest time a foreign job is believed to run on after
	// its module went out of sight.
	maxForeignWait = 7 * 24 * time.Hour
)

// KnownJob is a job that is thought to be in its module still. It lets the planner
// count on the job while no reading shows it.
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

	// foreign: the engine did not start it. It is kept for the planner only, never
	// collected or taken for ours, and forgotten instead of GivenUp. State keeps
	// these apart, in Others.
	foreign bool
}

// output is a product of one run.
type output struct {
	Name   string          `json:"name"`
	TypeID json.RawMessage `json:"type_id"`
	PerRun float64         `json:"per_run"`
}

// know keeps the job in m as it was read.
func (e *Engine) know(m module, foreign bool, now time.Time) {
	due := now.Add(m.left)
	old, ok := e.jobs[m.ID]
	if ok && m.Job.ID == "" { // Another job may have none either.
		was, _ := readEntry(old.Entry)
		ok = ok && was.RecipeID == m.Job.RecipeID && was.Runs == m.Job.Runs
	}
	if ok = ok && old.JobID == m.Job.ID && old.foreign == foreign && old.Read && !old.GivenUp; ok && m.Job.State == jobReady {
		due = old.Due
		if due.After(now) {
			due = now
		}
	}
	if ok && old.State == m.Job.State && due.Sub(old.Due).Abs() <= dueDrift {
		return // Every reading would be saved otherwise.
	}
	e.jobs[m.ID] = KnownJob{JobID: m.Job.ID, State: m.Job.State, Entry: m.entry, Read: true, Due: due, foreign: foreign}
	e.capForeign()
}

// learnProduct takes the name of the product from a job that makes just one: a plan that
// had the recipe may not have been made in this run of the program.
func (e *Engine) learnProduct(m module) {
	if _, known := e.products[m.Job.RecipeID]; known {
		return
	}
	var entry struct {
		Job struct {
			Makes []product `json:"makes"`
		} `json:"job"`
	}
	if json.Unmarshal(m.entry, &entry) == nil && len(entry.Job.Makes) == 1 && entry.Job.Makes[0].TypeName != "" {
		e.products[m.Job.RecipeID] = entry.Job.Makes[0].TypeName
	}
}

// capForeign forgets the foreign jobs above maxForeign, those that end first.
func (e *Engine) capForeign() {
	var ids []string
	for _, id := range slices.Sorted(maps.Keys(e.jobs)) {
		if e.jobs[id].foreign {
			ids = append(ids, id)
		}
	}
	slices.SortStableFunc(ids, func(a, b string) int { return e.jobs[a].Due.Compare(e.jobs[b].Due) })
	for _, id := range ids[:max(0, len(ids)-maxForeign)] {
		delete(e.jobs, id)
	}
}

// takes returns how long a job runs, or 0 if list_recipes has not said.
func (e *Engine) takes(m module, recipeID string, runs int) time.Duration {
	c := e.checks[checkKey{m.Name, recipeID}]
	return max(0, time.Duration(float64(runs)*c.runSeconds*float64(time.Second)))
}

// product is an entry of makes in list_industry, and of outputs in the reply to start_job.
type product struct {
	Quantity float64         `json:"quantity"`
	TypeID   json.RawMessage `json:"type_id"`
	TypeName string          `json:"type_name"`
}

// usual is what the recipe of a job makes, if list_recipes has said so.
func (e *Engine) usual(m module, job observe.Job) []product {
	makes := []product{}
	for _, o := range e.checks[checkKey{m.Name, job.RecipeID}].outputs {
		if len(o.TypeID) > 0 {
			makes = append(makes, product{o.PerRun * float64(job.Runs), o.TypeID, o.Name})
		}
	}
	return makes
}

// expect keeps a job that was not read yet, as one of ours. takes is 0 if not known.
func (e *Engine) expect(m module, job observe.Job, makes []product, takes time.Duration, now time.Time) {
	left := takes
	if left <= 0 {
		left = TStuck // For the planner only.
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

// jobEnd is when a job whose module is missing since first is given up.
func (e *Engine) jobEnd(known KnownJob, first time.Time) time.Time {
	latest := first.Add(maxForeignWait)
	if known.Due.After(first) {
		first = known.Due
	}
	if known.foreign && first.After(latest) {
		first = latest
	}
	return first.Add(e.outOfSightFor())
}

// resumeReading forgets how many readings lacked something if there was none for
// long: the first ones after a gap may be partial.
func (e *Engine) resumeReading(now time.Time) {
	if now.Before(e.lastRead) || now.Sub(e.lastRead) > maxGap {
		clear(e.unlisted)
		clear(e.lacking)
		for _, list := range e.unconfirmed {
			for i := range list {
				list[i].free = 0
			}
		}
	}
	e.lastRead = now
}

// missing follows the modules with a known job or a lost start that are not listed.
func (e *Engine) missing(modules []module, now time.Time) {
	for _, m := range modules {
		delete(e.missingSince, m.ID)
		delete(e.unlisted, m.ID)
	}
	ids := slices.AppendSeq(slices.Collect(maps.Keys(e.jobs)), maps.Keys(e.unconfirmed))
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		if !slices.ContainsFunc(modules, func(m module) bool { return m.ID == id }) {
			e.countReading(e.unlisted, id)
			delete(e.lacking, id) // Not in a row any more.
			e.outOfReach(id, now, false)
		}
	}
	for id := range e.stoodAside { // Back, and a job in it was looked at.
		if _, missing := e.missingSince[id]; !missing {
			e.makeBrief(id)
			delete(e.stoodAside, id)
		}
	}
}

// outOfReach is called when a module is not there: it is not listed, or the game
// does not know it although it is. The job in it, whoever started it, and the
// starts without an answer are kept for the window, which begins with the first such
// call, but not before the job could have finished: until then its work must not be
// started again. Only the pilot can end it sooner, see letGoOthers. What is given up is
// reported a tick before its work may start.
func (e *Engine) outOfReach(moduleID string, now time.Time, listed bool) {
	known, kept := e.jobs[moduleID]
	kept = kept && !known.GivenUp
	attempts := lostOnly(e.unconfirmed[moduleID])
	if !kept && len(attempts) == 0 {
		return
	}
	first, enough := since(e.missingSince, moduleID, now), e.unlisted[moduleID] >= e.goneAfter()
	// A lost call may have started its job after the last reading.
	for i := range e.unconfirmed[moduleID] {
		e.unconfirmed[moduleID][i].free = 0
	}
	if kept {
		job, counted := readEntry(known.Entry)
		whose := "our job"
		if known.foreign {
			whose = "a job that is not known as ours"
		}
		d := Decision{Kind: Stuck, ModuleID: moduleID, Recipe: job.Recipe, RecipeID: job.RecipeID, Runs: job.Runs}
		switch end := e.jobEnd(known, first); {
		case enough && (now.After(end) || e.letGo[moduleID] && e.inAnotherShip(moduleID)):
			kept = false
			delete(e.letGo, moduleID)
			if known.foreign {
				delete(e.jobs, moduleID) // If it turns up, it is met like a new one.
			} else {
				known.GivenUp = true
				e.jobs[moduleID] = known
				delete(e.own, moduleID)
				delete(e.seen, moduleID)
			}
			e.replanDue, e.gaveUp = true, true
			d.Text = fmt.Sprintf("module %s with %s did not come back, the job is given up and its work may be planned again", moduleID, whose)
			e.emit(d)
		case listed:
			d.Text = unknownText(moduleID) + ": " + whose + " in it waits"
			e.alert("unknown:"+moduleID, d)
		default:
			d.Text = fmt.Sprintf("module %s with %s is no longer listed: the goal is not complete without the job; if it stays away, its work is planned again after %s", moduleID, whose, stamp(end))
			if !counted {
				d.Text += fmt.Sprintf("; the output is not known, so %s is not started again until then", e.Called(job.RecipeID, job.Recipe))
			}
			if known.foreign && !e.away && e.inAnotherShip(moduleID) {
				d.Text += "; it looks like a module of another ship: if it is, continue, and the job is not waited for"
			}
			e.alert("vanished:"+moduleID, d)
		}
	}
	over := func(a Attempt) bool { return enough && a.Lost && now.Sub(first) > e.outOfSightFor()+a.Takes }
	for _, a := range attempts {
		d := Decision{Kind: Stuck, ModuleID: moduleID, Recipe: a.Recipe, RecipeID: a.RecipeID, Runs: a.Runs}
		if over(a) {
			e.gaveUp = true
			d.Text = fmt.Sprintf("module %s did not come back after a start without an answer: whether the job runs is not known, its work may be started again", moduleID)
			e.emit(d)
		} else if h, held := e.holdOf(a.RecipeID, now); held {
			e.reportHold(a.RecipeID, d, h)
		}
	}
	e.keepAttempts(moduleID, func(a Attempt) bool { return !over(a) })
	if !kept && len(lostOnly(e.unconfirmed[moduleID])) == 0 {
		delete(e.missingSince, moduleID)
	}
}

func unknownText(moduleID string) string {
	return "the game does not know module " + moduleID + " at the moment, although it lists it"
}

// reportHold says why a recipe is not started. d names the recipe.
func (e *Engine) reportHold(recipeID string, d Decision, h hold) {
	d.Kind = Stuck
	d.Text = fmt.Sprintf("%s is not started again until %s, or later if its module goes out of sight again: %s", e.Called(d.RecipeID, d.Recipe), stamp(h.until), h.why)
	e.alert("held:"+recipeID, d)
}

// outOfSight returns the modules that are not listed and have a job still counted
// on.
func (e *Engine) outOfSight(listed func(moduleID string) bool) (ids []string) {
	for _, id := range slices.Sorted(maps.Keys(e.jobs)) {
		if known := e.jobs[id]; !known.GivenUp && !listed(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func parseModule(entry json.RawMessage) (module, error) {
	modules, err := parseModules(json.RawMessage(`{"modules":[` + string(entry) + `]}`))
	if err != nil {
		return module{}, err
	}
	return modules[0], nil
}

// readEntry returns the job in an entry of list_industry, and whether the planner
// can count on its output: it needs the type and the quantity.
func readEntry(entry json.RawMessage) (job observe.Job, counted bool) {
	if m, err := parseModule(entry); err == nil && m.Job != nil {
		job = *m.Job
	}
	var made struct {
		Job struct {
			Makes []struct {
				TypeID   any     `json:"type_id"`
				Quantity float64 `json:"quantity"`
			} `json:"makes"`
		} `json:"job"`
	}
	if json.Unmarshal(entry, &made) != nil {
		return job, false
	}
	for _, m := range made.Job.Makes {
		if _, ok := m.TypeID.(float64); ok && m.Quantity > 0 {
			return job, true
		}
	}
	return job, false
}

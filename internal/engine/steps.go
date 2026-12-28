package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/observe"
)

// step is a step of the plan and the runs of it not started yet.
type step struct {
	Step
	left int
}

type stepKey struct{ moduleID, recipeID string }

func (s *step) key() stepKey { return stepKey{s.ModuleID, s.RecipeID} }

// memo is what refusals taught about a recipe in a module. It outlives the plan and
// ends with a start. That the stacks were refused is kept apart, see Engine.noStacks.
type memo struct {
	rest    time.Time // not to be started before
	maxRuns int       // the limit the game named, if it did
	unknown int       // times in a row the game did not know the listed module
}

// checkKey: with rounds each module has its own turn and its own answers, see keyOf and
// answer. With one action in a tick, as of old, it has the name of the module and not its id: modules of one name run
// the same recipes from the same cargo.
type checkKey struct{ module, recipeID string }

// check is what list_recipes said about the input of a recipe.
type check struct {
	name         string // of the module it was asked for
	at           time.Time
	cargoVersion int
	covered      int
	maxRuns      int
	missing      []string
	outputs      []output
	runSeconds   float64
	// takes holds the stacks the game would take for the inputs. nil: it did not list
	// them for every input.
	takes map[string]bool
	// have and perRun are of the input, if the recipe has just one.
	have, perRun float64
	inputs       []input // less what the last starts have taken, see spend
	// corrected: that made a difference. Such an answer holds for TAct only.
	corrected bool
}

// covers is how many runs of s the cargo is good for. Of a step that is to leave some of
// its input nothing is started unless the game says how much of it there is.
func (c check) covers(s *step) int {
	if s.Keep == 0 {
		return c.covered
	}
	if c.perRun <= 0 {
		return 0
	}
	return max(0, min(c.covered, int(math.Floor((c.have-float64(s.Keep))/c.perRun+1e-9))))
}

// lack names what keeps s from being started.
func (c check) lack(s *step) string {
	if len(c.missing) == 0 && s.Keep > 0 {
		return fmt.Sprintf("%d units of it are to be left", s.Keep)
	}
	return strings.Join(c.missing, ", ")
}

// unknownModule is the game's answer when a module is not there at the moment.
const unknownModule = "unknown_module"

const notCurrent = "the module is not among the current ones, the step is dropped"

// dropUnknown removes the steps of modules that are not there.
func (e *Engine) dropUnknown(modules []module, stale bool) {
	e.steps = slices.DeleteFunc(e.steps, func(s *step) bool {
		if slices.ContainsFunc(modules, func(m module) bool { return m.ID == s.ModuleID }) {
			return false
		}
		if s.left < 1 {
			return true
		}
		e.drop(s, notCurrent)
		e.replanDue = e.replanDue || stale
		return true
	})
}

func (e *Engine) drop(s *step, text string) {
	e.incomplete = true
	e.alert("dropped:"+s.ModuleID+":"+s.RecipeID, Decision{Kind: DroppedStep, ModuleID: s.ModuleID, Recipe: s.Name, RecipeID: s.RecipeID, Runs: s.left, Text: text})
	s.left = 0
}

// work goes round the modules, so that short jobs in one of them do not take
// every action, and stops when no more actions are due. Without a goal it only
// collects.
func (e *Engine) work(ctx context.Context, modules []module, now time.Time, aimless bool) {
	if !aimless && e.fresh(now) && e.mayAct() && !e.stopped("start_job", now) {
		e.grantChecks(modules, now)
	}
	first := max(0, slices.IndexFunc(modules, func(m module) bool { return m.ID == e.next }))
	for i := range modules {
		if !e.mayAct() {
			return
		}
		at := (first + i) % len(modules)
		m, before, again := modules[at], e.acted, false
		switch {
		case e.allowed.bars(m.ID), e.lacking[m.ID] > 0:
		case m.Job != nil:
			if !e.stopped("collect_output", now) && e.owns(m) && m.Job.State == jobReady && !e.waitsForRoom(m) && !now.Before(e.collectAfter[m.ID]) {
				again = e.collect(ctx, m, now)
			}
		case m.Online && !aimless && !e.gaveUp:
			if e.stopped("start_job", now) {
				delete(e.startable, m.ID) // Reported already.
			} else if e.fresh(now) {
				again = e.fill(ctx, m, now)
			} else {
				e.alert("no_plan", Decision{Kind: NoPlan, Text: "no plan newer than 10 min, no job is started"})
			}
		}
		if e.acted != before {
			e.next = modules[(at+1)%len(modules)].ID
			if again {
				e.next = m.ID
			}
		}
	}
}

// fill starts in a free module the first step whose input covers it in full, or
// else the first one covered for at least one run. A step without input does not
// hold the module. It reports whether the module is to be tried again next.
func (e *Engine) fill(ctx context.Context, m module, now time.Time) bool {
	var best *step
	var runs int
	var waiting []*step
	var missing []string
	open, unchecked := false, false
	for _, s := range e.steps {
		if s.ModuleID != m.ID || s.left <= 0 {
			continue
		}
		open = true
		if e.resting(s, now) {
			continue
		}
		limit := 0
		if known := e.memos[s.key()]; known != nil {
			limit = known.maxRuns
		}
		if h, held := e.holdOf(s.RecipeID, now); held {
			e.reportHold(s.RecipeID, Decision{ModuleID: m.ID, Recipe: s.Name, RecipeID: s.RecipeID, Runs: s.left}, h)
			continue
		}
		allowed := e.allowance(s)
		if allowed < 1 {
			continue
		}
		if c, ok := e.answer(m, s, now); !e.granted[e.keyOf(m, s.RecipeID)] && !(ok && e.valid(c, s, now)) {
			// Not its turn: it keeps waiting, or a start waits for a new answer.
			if ok && c.covers(s) < 1 {
				waiting = append(waiting, s)
				missing = append(missing, c.lack(s))
			} else {
				unchecked = true
			}
			continue
		}
		c, ok := e.check(ctx, m, s, now)
		if e.halted || e.resting(s, now) {
			return false // It rests since this check: the game does not know the module.
		}
		if !ok {
			break
		}
		if s.left <= 0 { // The check found that there is no such recipe.
			continue
		}
		want := min(s.left, c.maxRuns, allowed)
		if limit > 0 {
			want = min(want, limit)
		}
		n := min(want, c.covers(s))
		if n < 1 {
			waiting = append(waiting, s)
			missing = append(missing, c.lack(s))
			continue
		}
		if best == nil || n == want {
			best, runs = s, n
		}
		if n == want {
			break
		}
	}
	if !open {
		delete(e.free, m.ID)
		delete(e.startable, m.ID)
		return false
	}
	free := since(e.free, m.ID, now)
	if best != nil {
		if idle := now.Sub(since(e.startable, m.ID, now)); idle > TIdle {
			e.alert("idle:"+m.ID, Decision{Kind: Stuck, ModuleID: m.ID, Recipe: best.Name, RecipeID: best.RecipeID, Runs: runs, Text: fmt.Sprintf("the module has been free for %d min although there is work for it", int(idle.Minutes()))})
		}
		return e.start(ctx, m, best, runs, now)
	}
	if !unchecked {
		delete(e.startable, m.ID)
	}
	for i, s := range waiting {
		d := Decision{ModuleID: m.ID, Recipe: s.Name, RecipeID: s.RecipeID, Runs: s.left}
		key := m.ID + ":" + s.RecipeID
		d.Kind, d.Text = WaitingInput, "waiting for input: "+missing[i]
		e.alert("waiting:"+key, d)
		if waited := now.Sub(free); waited > TStuck {
			d.Kind, d.Text = Stuck, fmt.Sprintf("has been waiting for input for %d min: %s", int(waited.Minutes()), missing[i])
			e.alert("starved:"+key, d)
		}
	}
	return false
}

// since returns the time kept under id, or keeps now.
func since(times map[string]time.Time, id string, now time.Time) time.Time {
	if at, ok := times[id]; ok {
		return at
	}
	times[id] = now
	return now
}

// check asks how many runs the cargo covers. ok is false if the game did not say.
func (e *Engine) check(ctx context.Context, m module, s *step, now time.Time) (check, bool) {
	key := e.keyOf(m, s.RecipeID)
	if c, ok := e.answer(m, s, now); ok && e.valid(c, s, now) {
		e.checks[key] = c
		return c, true
	}
	e.checksAsked[key] = now
	delete(e.granted, key)
	if e.round != nil {
		e.round.checks--
	}
	r := e.call(ctx, "list_recipes", map[string]json.RawMessage{"module_id": m.raw, "recipe_id": s.recipeArg()})
	if r.outcome == refused && r.reason == unknownModule {
		e.unknownHere(m, s, now)
		return check{}, false
	}
	if r.outcome == refused && r.reason == "unknown_recipe" {
		e.drop(s, "the module has no such recipe, the step is dropped")
		return check{}, true
	}
	if r.reason == notSent {
		e.drop(s, "the plan has an id that is not one, the step is dropped")
		return check{}, true
	}
	if r.outcome != executed {
		return check{}, false
	}
	var reply struct {
		Recipes []struct {
			ID      observe.ID `json:"recipe_id"`
			Name    string     `json:"name"`
			MaxRuns float64    `json:"max_runs"`
			Covered float64    `json:"runs_covered"`
			Seconds float64    `json:"run_seconds"`
			Outputs []output   `json:"outputs_per_run"`
			Inputs  []struct {
				Name string          `json:"name"`
				Type json.RawMessage `json:"type_id"`
				Per  float64         `json:"per_run"`
				Have float64         `json:"you_have"`
				// Stacks are those that qualify: not every stack of a type does.
				Stacks []struct {
					ID observe.ID `json:"item_id"`
				} `json:"stacks"`
			} `json:"inputs_per_run"`
		} `json:"recipes"`
	}
	if json.Unmarshal(r.reply.Raw, &reply) != nil {
		return check{}, false
	}
	for _, recipe := range reply.Recipes {
		if string(recipe.ID) != s.RecipeID {
			continue
		}
		c := check{name: m.Name, at: now, cargoVersion: e.cargoVersion, covered: int(recipe.Covered), maxRuns: max(1, int(recipe.MaxRuns)), outputs: recipe.Outputs, runSeconds: recipe.Seconds}
		if len(recipe.Inputs) > 0 {
			c.takes = map[string]bool{}
		}
		for _, input := range recipe.Inputs {
			if input.Stacks == nil {
				c.takes = nil
			}
			var stacks []string
			for _, stack := range input.Stacks {
				stacks = append(stacks, string(stack.ID))
				if c.takes != nil {
					c.takes[string(stack.ID)] = true
				}
			}
			in := e.leftOf(s, inputOf(input.Name, input.Type, input.Have, input.Per, input.Stacks != nil, stacks))
			if in.have < input.Have {
				c.covered, c.corrected = coveredBy(c.covered, in), true
			}
			c.inputs = append(c.inputs, in)
			if in.have < in.perRun {
				c.missing = append(c.missing, input.Name)
			}
		}
		if len(recipe.Inputs) == 1 {
			c.have, c.perRun = c.inputs[0].have, c.inputs[0].perRun
		}
		if recipe.Name != "" {
			s.Name = recipe.Name
		}
		e.checks[key] = c
		if e.round != nil && c.covered > 0 {
			e.round.asked[checkKey{m.Name, s.RecipeID}] = true
		}
		return c, true
	}
	return check{}, false
}

// stackRefusals are the reasons with which the game refuses a start because of the
// stacks it names.
var stackRefusals = []string{"not_an_input"}

// wrongStacks reports whether the game has refused a start, which then has not
// happened, for the stacks it named.
func (r result) wrongStacks(withItems bool) bool {
	return withItems && r.outcome == refused && slices.Contains(stackRefusals, r.reason)
}

// namesStacks tells whether a start is to name the stacks of the plan. The planner
// picks them by type and amount; that a stack of the right type has lost the trait an
// input asks for shows in the game's list for the recipe only. Not naming them is no
// worse a start: the game picks the stacks.
func (e *Engine) namesStacks(m module, s *step) bool {
	if len(s.ItemIDs) == 0 || e.noStacks[s.RecipeID] {
		return false
	}
	takes := e.checks[e.keyOf(m, s.RecipeID)].takes
	return takes == nil || !slices.ContainsFunc(s.ItemIDs, func(id string) bool { return !takes[id] })
}

// start starts n runs of s. It reports whether the module is to be tried again
// next: with the limit on runs the game has named, or without the stacks it refused.
func (e *Engine) start(ctx context.Context, m module, s *step, n int, now time.Time) bool {
	known := e.memos[s.key()]
	if known == nil {
		known = &memo{}
	}
	args := map[string]json.RawMessage{
		"module_id": m.raw,
		"recipe_id": s.recipeArg(),
		"runs":      json.RawMessage(strconv.Itoa(n)),
	}
	named := e.namesStacks(m, s)
	if named {
		args["item_ids"] = s.itemsArg()
	}
	if allow.Check("start_job", args, allow.Produce) != nil {
		e.drop(s, "the plan has an id that is not one, the step is dropped")
		return false
	}
	r := e.act(ctx, m.ID, "start_job", args, &Attempt{RecipeID: s.RecipeID, Recipe: s.Name, Runs: n, Takes: e.takes(m, s.RecipeID, n), WithItems: named})
	if r.outcome == deferred {
		return false
	}
	e.cargoVersion++
	d := Decision{ModuleID: m.ID, Recipe: s.Name, RecipeID: s.RecipeID, Runs: n}
	var reply struct {
		JobID   observe.ID `json:"job_id"`
		Runs    float64    `json:"runs"`
		Outputs []product  `json:"outputs"`
	}
	switch {
	case r.outcome == executed && json.Unmarshal(r.reply.Raw, &reply) == nil && reply.JobID != "":
		d.Kind, d.Text = Started, "started"
		if started := int(reply.Runs); started > 0 && started != n {
			d.Runs, d.Text = started, fmt.Sprintf("started %d of the %d runs asked for", started, n)
		}
		s.left -= d.Runs
		e.started[s.RecipeID] += d.Runs
		e.planUsed = true
		e.spend(e.keyOf(m, s.RecipeID), d.Runs)
		*known = memo{}
		e.forget(m.ID)
		e.failOthers(m.ID, e.now())
		id := string(reply.JobID)
		e.own[m.ID] = id
		// It counts as running until the next reading says how long it takes.
		job := observe.Job{ID: id, RecipeID: s.RecipeID, Recipe: s.Name, Runs: d.Runs}
		e.seen[m.ID] = seenJob{Job: job, at: now, left: TStuck}
		makes := e.usual(m, job)
		if s.Refine && len(reply.Outputs) > 0 {
			makes = reply.Outputs // The yield of these stacks: the recipe tells the full one.
		}
		e.expect(m, job, makes, e.takes(m, s.RecipeID, d.Runs), now)
		e.emit(d)
		e.unsaved = &d
		return false
	case r.outcome == executed || r.outcome == unknown:
		e.replanDue, e.last = true, unknown
		d.Kind, d.Text = StartUnconfirmed, "no answer to the start, the next reading will tell"
		e.emit(d)
		return false
	case r.reason == notSent:
		e.drop(s, "the call was not permitted, the step is dropped")
		return true
	case r.outcome == notExecuted, r.reason == "busy":
		e.settleBusy(m, r.reply, now)
		return false
	}
	if r.reason == unknownModule {
		e.unknownHere(m, s, now)
		return false
	}
	e.memos[s.key()] = known
	if limit := maxRuns(r.reply); r.reason == "too_many_runs" && limit >= 1 && limit < n && known.maxRuns == 0 {
		known.maxRuns = limit
		return true
	}
	d.Kind, d.Text = RefusedStart, "the game refused to start the job: "+r.reason
	e.alert("refused:"+m.ID+":"+s.RecipeID+":"+r.reason, d)
	if r.wrongStacks(named) {
		// Nothing was started, and the game may pick the stacks itself: the same start
		// without them is next, and does not rest.
		e.noStacks[s.RecipeID] = true
		return true
	}
	*known = memo{rest: now.Add(TRecheck)}
	e.replanDue = true
	return false
}

// unknownHere lets a step rest after the game did not know its module, longer each
// time. If the module is gone, the next reading drops the step.
func (e *Engine) unknownHere(m module, s *step, now time.Time) {
	known := e.memos[s.key()]
	if known == nil {
		known = &memo{}
		e.memos[s.key()] = known
	}
	pause := min(TUnknownMax, TRecheck<<min(known.unknown, 4))
	known.unknown++
	known.rest = now.Add(pause)
	e.outOfReach(m.ID, now, true)
	if e.round != nil {
		e.round.unknown[m.ID] = true
	}
	e.alert("unknown:"+m.ID, Decision{Kind: Stuck, ModuleID: m.ID, Recipe: s.Name, RecipeID: s.RecipeID, Runs: s.left, Text: fmt.Sprintf("%s: %s is tried again in %d min", unknownText(m.ID), e.Called(s.RecipeID, s.Name), int(pause.Minutes()))})
}

// settleBusy looks at the job the game named when it refused a start as busy: it
// may be the one an earlier lost call has started. If none was lost, the pilot
// or another program has started it, and its work is not to be done again.
func (e *Engine) settleBusy(m module, reply gp.Reply, now time.Time) {
	var job struct {
		ID           observe.ID `json:"job_id"`
		RecipeID     observe.ID `json:"recipe_id"`
		Recipe       string     `json:"recipe"`
		State        string     `json:"state"`
		Runs         float64    `json:"runs"`
		Left         float64    `json:"seconds_left"`
		StartedByYou *bool      `json:"started_by_you"`
	}
	if json.Unmarshal(gp.Detail(reply)["job"], &job) != nil || job.ID == "" {
		return
	}
	if job.State != jobRunning && job.State != jobReady && job.State != jobPaused {
		return
	}
	if e.own[m.ID] == string(job.ID) {
		return // Counted already, only the reading was late.
	}
	mine := job.StartedByYou == nil || *job.StartedByYou
	if a, ok := e.match(m.ID, string(job.RecipeID), int(job.Runs), e.unconfirmedFor(), e.now()); ok && mine {
		runs := e.confirm(m.ID, a, string(job.ID), job.Recipe, int(job.Runs))
		confirmed := observe.Job{ID: string(job.ID), RecipeID: a.RecipeID, Recipe: job.Recipe, Runs: runs}
		e.expect(m, confirmed, e.usual(m, confirmed), a.Takes, now)
		return
	}
	theirs := observe.Job{ID: string(job.ID), RecipeID: string(job.RecipeID), Recipe: job.Recipe, Runs: int(job.Runs)}
	e.countOn(m.ID, theirs)
	takes := time.Duration(job.Left * float64(time.Second))
	if takes <= 0 {
		takes = e.takes(m, theirs.RecipeID, theirs.Runs)
	}
	e.expect(m, theirs, e.usual(m, theirs), takes, now)
	if known := e.jobs[m.ID]; known.JobID == theirs.ID {
		known.foreign = true
		e.jobs[m.ID] = known
		e.capForeign()
	}
}

func maxRuns(reply gp.Reply) int {
	var n float64
	if json.Unmarshal(gp.Detail(reply)["max_runs"], &n) != nil {
		return 0
	}
	return int(n)
}

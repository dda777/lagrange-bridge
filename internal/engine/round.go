package engine

import (
	"context"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"time"
)

const (
	// DefaultActionPause: see Config.
	DefaultActionPause = time.Second
	// MaxActionsPerTick is the most actions of a round, whatever Config says.
	MaxActionsPerTick = 16
	// roundFor is the time after which a round makes no more actions: a new one begins with
	// a new reading.
	roundFor = 45 * time.Second
	// readingFor is how old the reading may be that an action of a round relies on.
	readingFor = 10 * time.Second
)

// round is a reading of the production and the actions that follow from it. Each call of
// Tick makes one of them and returns, so that the caller can do its own work in between and
// a word of the pilot counts before the next one. In a round
//
//   - every finished job of the engine is collected first, then a job is started in every
//     free module the plan has work for: each module gets at most one of each;
//   - no action relies on a reading from before the last action in its module, and none is
//     started before a reading has shown what the collects have left, or on a reading older
//     than readingFor;
//   - whatever is not as expected ends it: an action that was not carried out, or whose
//     outcome is not known, a reading that shows another job than the one that should be
//     there, a change of Control.
//
// The rules for a single action are the same as without rounds. What may start at the same
// time is up to list_recipes: see spend.
type round struct {
	began   time.Time
	control Control
	limit   int // actions
	actions int

	modules []module // the last reading
	readAt  time.Time
	// expected holds the job each module should have, by module id; "" is none.
	expected map[string]string
	// changed: there was a collect since the reading, so that no start may rely on it.
	changed            bool
	collected, started map[string]bool // by module id
	unknown            map[string]bool // modules the game did not know since the reading

	planned bool              // checks is set
	checks  int               // how many calls of list_recipes are left
	asked   map[checkKey]bool // by name of the module: those in which there was input for a job
}

// batches reports whether more than one action may follow from a reading.
func (e *Engine) batches() bool { return e.Config.ActionsPerTick != 1 }

// MostActions is how many actions may follow from one reading, however many modules there are.
func (e *Engine) MostActions() int {
	if n := e.Config.ActionsPerTick; n > 0 {
		return min(n, MaxActionsPerTick)
	}
	return MaxActionsPerTick
}

// pause is the least time between the last action and the next one.
func (e *Engine) pause() time.Duration {
	switch {
	case !e.batches():
		return TAct
	case !e.quick:
		return Tick
	case e.Config.ActionPause > 0:
		return e.Config.ActionPause
	}
	return DefaultActionPause
}

// Eager reports whether there is more to do than to watch the jobs: a round is open, or a
// new one is to begin with a new reading. Then the next Tick is due at NotBefore, and not
// after the usual interval.
func (e *Engine) Eager() bool { return e.eager }

// EndRound makes the next Tick read the production. It is for a caller that has changed
// something in the game by itself.
func (e *Engine) EndRound() { e.round = nil }

func (e *Engine) newRound(control Control, modules []module, now time.Time) *round {
	control.Excluded, control.Only = maps.Clone(control.Excluded), slices.Clone(control.Only)
	r := &round{began: now, control: control, modules: modules, readAt: now, limit: e.Config.ActionsPerTick,
		expected: jobsOf(modules), collected: map[string]bool{}, started: map[string]bool{}, unknown: map[string]bool{}, asked: map[checkKey]bool{}}
	if r.limit <= 0 {
		for _, m := range modules {
			if !e.allowed.bars(m.ID) {
				r.limit += 2
			}
		}
	}
	r.limit = min(r.limit, MaxActionsPerTick)
	return r
}

func jobsOf(modules []module) map[string]string {
	jobs := map[string]string{}
	for _, m := range modules {
		jobs[m.ID] = ""
		if m.Job != nil {
			jobs[m.ID] = m.Job.ID
		}
	}
	return jobs
}

// holds reports whether the round goes on: nobody has changed what the engine may do, and
// it is not too old.
func (r *round) holds(c Control, now time.Time) bool {
	was := r.control
	return c.State == was.State && c.Goal == was.Goal && c.Resume == was.Resume && maps.Equal(c.Excluded, was.Excluded) &&
		slices.Equal(c.Only, was.Only) && r.young(now)
}

func (r *round) young(now time.Time) bool { return now.Sub(r.began) < roundFor }

// settling reports whether the last action was so short ago that the cargo may not show it
// yet: a plan made from that would have its work in it again.
func (e *Engine) settling(now time.Time) bool {
	return e.batches() && !e.acted.IsZero() && now.Sub(e.acted) < Tick
}

// takeOver brings what is known up to date with a reading. Those of a round follow each
// other quickly, and a job is not gone because three of them in a few seconds lack it: such
// a reading counts for GoneAfter only if the last one that did is a Tick old.
func (e *Engine) takeOver(modules []module, now time.Time) {
	e.counts = !e.batches() || now.Before(e.countedAt) || now.Sub(e.countedAt) >= Tick
	if e.counts {
		e.countedAt = now
	}
	e.locate(modules)
	e.join(modules)
	e.resumeReading(now)
	e.account(modules, now)
}

// countReading counts a reading that lacks something, the first one in any case.
func (e *Engine) countReading(lacks map[string]int, moduleID string) {
	if e.counts || lacks[moduleID] == 0 {
		lacks[moduleID]++
	}
}

// look reads the production within the round. It reports whether all is as expected.
func (e *Engine) look(ctx context.Context, now time.Time) (ok bool, err error) {
	r := e.round
	_, modules, err := e.readIndustry(ctx)
	if err != nil {
		e.surprise()
		return false, err
	}
	e.takeOver(modules, now)
	if e.away || e.gaveUp || !maps.Equal(r.expected, jobsOf(modules)) {
		e.surprise()
		e.replanDue = true
		return false, nil
	}
	r.modules, r.readAt, r.changed = modules, now, false
	return true, nil
}

// surprise ends the round because something is not as expected: the next one begins at the
// usual pace. A new plan is asked for by whatever has made the last one doubtful.
func (e *Engine) surprise() { e.round, e.quick, e.eager = nil, false, false }

// advance makes the next action of the round, or ends it.
func (e *Engine) advance(ctx context.Context, now time.Time) error {
	r := e.round
	if !e.mayAct() {
		// A round that has begun waits for its next action, a new one begins with the first.
		if e.halted || r.actions == 0 {
			e.round = nil
		}
		e.eager = e.round != nil
		return nil
	}
	collects, starts := e.collects(now), !e.gaveUp && e.starts(now)
	if (collects || starts) && now.Sub(r.readAt) > readingFor || !collects && starts && r.changed {
		if ok, err := e.look(ctx, now); !ok {
			return err
		}
		starts = e.starts(now)
	}
	for _, m := range e.inTurn() {
		if e.collectable(m, now) {
			again := e.collect(ctx, m, now)
			if e.settle(m, r.collected, again && e.last != executed) {
				r.changed, r.expected[m.ID] = true, ""
				for i := range e.drawn {
					e.drawn[i].old = true
				}
				e.endIfDone(now)
			}
			return nil
		}
	}
	if starts && !r.changed {
		e.grantRound(now)
		for _, m := range e.inTurn() {
			if !e.startIn(m) || !e.hasWork(m) {
				continue
			}
			again := e.fill(ctx, m, now)
			if e.idle {
				if e.settle(m, r.started, again) {
					r.expected[m.ID] = e.own[m.ID]
					r.checks++ // The next step may want what this job has taken.
					e.endIfDone(now)
				}
				return nil
			}
			if !e.mayAct() { // A reading brought no answer.
				e.surprise()
				return nil
			}
			if r.unknown[m.ID] { // The others of its name still want the answer.
				e.grantRound(now)
			}
		}
	}
	e.end(now)
	return nil
}

// endIfDone ends the round after its last action.
func (e *Engine) endIfDone(now time.Time) {
	if e.round != nil && !e.collects(now) && !e.starts(now) {
		e.end(now)
	}
}

// end is called when the reading leaves nothing more to do.
func (e *Engine) end(now time.Time) {
	e.useUp(now)
	e.round, e.quick, e.eager = nil, false, false
}

// settle takes in that an action in m was tried. Only one that was carried out lets the
// round go on. again: m is the first to be tried in the next one.
func (e *Engine) settle(m module, done map[string]bool, again bool) (ok bool) {
	r := e.round
	if e.last == deferred { // Nothing was sent.
		e.round = nil
		return false
	}
	at := slices.IndexFunc(r.modules, func(o module) bool { return o.ID == m.ID })
	e.next = r.modules[(at+1)%len(r.modules)].ID
	if again {
		e.next = m.ID
	}
	if e.last != executed {
		e.surprise()
		return false
	}
	r.actions++
	done[m.ID] = true
	now := e.now()
	switch {
	case r.actions >= r.limit:
		e.round = nil
	case r.young(now):
		e.quick, e.eager = true, true
	default: // The rest is for a new reading, and for a new plan if that is due.
		e.round, e.quick = nil, !e.planDue(now)
		e.eager = e.quick
	}
	return true
}

// inTurn gives the modules, first the one whose turn it is.
func (e *Engine) inTurn() []module {
	modules := e.round.modules
	first := max(0, slices.IndexFunc(modules, func(m module) bool { return m.ID == e.next }))
	return slices.Concat(modules[first:], modules[:first])
}

// collectable reports whether the round may collect the job in m.
func (e *Engine) collectable(m module, now time.Time) bool {
	return !e.round.collected[m.ID] && !e.allowed.bars(m.ID) && e.lacking[m.ID] == 0 && e.owns(m) && m.Job.State == jobReady &&
		!e.stopped("collect_output", now) && !e.waitsForRoom(m) && !now.Before(e.collectAfter[m.ID])
}

func (e *Engine) collects(now time.Time) bool {
	return slices.ContainsFunc(e.round.modules, func(m module) bool { return e.collectable(m, now) })
}

// startIn reports whether the round may start a job in m, as far as its state goes. After
// a collect the reading still shows the job: that m is free then is for look to prove.
func (e *Engine) startIn(m module) bool {
	r := e.round
	return !r.started[m.ID] && !r.unknown[m.ID] && !e.allowed.bars(m.ID) && e.lacking[m.ID] == 0 && m.Online && (m.Job == nil || r.changed && r.collected[m.ID])
}

func (e *Engine) hasWork(m module) bool {
	return slices.ContainsFunc(e.steps, func(s *step) bool { return s.ModuleID == m.ID && s.left > 0 })
}

// starts reports whether there is a free module with work for it.
func (e *Engine) starts(now time.Time) (some bool) {
	if e.round.control.Goal == "" {
		return false
	}
	for _, m := range e.round.modules {
		switch {
		case !e.startIn(m):
		case e.stopped("start_job", now):
			delete(e.startable, m.ID) // Reported already.
		case !e.fresh(now):
			e.alert("no_plan", Decision{Kind: NoPlan, Text: "no plan newer than 10 min, no job is started"})
		case e.hasWork(m):
			some = true
		default:
			delete(e.free, m.ID)
			delete(e.startable, m.ID)
		}
	}
	return some
}

// useUp asks for a new plan if the one in use has nothing left for a free module: what was
// made since may give it work.
func (e *Engine) useUp(now time.Time) {
	if e.planUsed && now.Sub(e.made) >= TIdle && slices.ContainsFunc(e.round.modules, func(m module) bool { return e.startIn(m) && !e.hasWork(m) }) {
		e.replanDue = true
	}
}

// grantRound picks the checks that may be made before the next start: first the steps a
// start of this round has left in doubt, then one for each free module, then those that
// were asked for longest ago. A round may make MaxChecksPerTick, and one more after each
// start.
func (e *Engine) grantRound(now time.Time) {
	r := e.round
	clear(e.granted)
	free := slices.DeleteFunc(e.inTurn(), func(m module) bool { return !e.startIn(m) || !e.hasWork(m) })
	if !r.planned {
		r.planned, r.checks = true, e.maxChecksPerTick()
	}
	names := map[string]string{}
	for _, m := range free {
		names[m.ID] = m.Name
	}
	kinds := map[checkKey]bool{} // One call does for all modules of a name.
	grant := func(key checkKey) {
		kind := checkKey{names[key.module], key.recipeID}
		if kinds[kind] || len(kinds) < r.checks {
			kinds[kind], e.granted[key] = true, true
		}
	}
	due := e.dueChecks(free, now)
	for _, key := range due {
		if r.asked[checkKey{names[key.module], key.recipeID}] {
			grant(key)
		}
	}
	var first []checkKey
	for _, m := range free {
		if keys := e.dueChecks([]module{m}, now); len(keys) > 0 {
			first = append(first, keys[0])
		}
	}
	e.oldestFirst(first)
	for _, key := range slices.Concat(first, due) {
		grant(key)
	}
}

// input is what list_recipes said about an input of a recipe.
type input struct {
	key          string // the type of the item, or the trait asked for
	have, perRun float64
	stacks       map[string]bool // those it can be taken from
	told         bool            // the game has listed them
}

// draw is what a start has taken from the hold.
type draw struct {
	at     time.Time
	runs   float64
	inputs []input // have is what it left
	old    bool    // there was a collect since
}

// apart reports whether the two recipes certainly take their inputs from other stacks.
func apart(a, b []input) bool {
	for _, i := range a {
		for _, j := range b {
			if !i.told || !j.told || i.key == j.key {
				return false
			}
			for id := range i.stacks {
				if j.stacks[id] {
					return false
				}
			}
		}
	}
	return true
}

// spend takes the input of a job that has just started off what is known of the cargo. An
// answer of list_recipes from before the start still holds for a recipe that takes its
// input from other stacks, and for one that had no input then. All others are asked for again
// before a start. What the game answers then may be from before the start as well: for TAct
// the job's input counts as gone whatever it says, see leftOf.
func (e *Engine) spend(key checkKey, runs int) {
	mine := e.checks[key]
	if !e.batches() {
		return
	}
	for other, c := range e.checks {
		if c.cargoVersion == e.cargoVersion-1 && other != key && (c.covered < 1 || apart(c.inputs, mine.inputs)) {
			c.cargoVersion = e.cargoVersion
			e.checks[other] = c
		}
	}
	d := draw{at: e.now(), runs: float64(runs), inputs: slices.Clone(mine.inputs)}
	for i := range d.inputs {
		d.inputs[i].have -= d.inputs[i].perRun * d.runs
	}
	e.drawn = append(e.recentDraws(), d)
}

func (e *Engine) recentDraws() []draw {
	now := e.now()
	e.drawn = slices.DeleteFunc(e.drawn, func(d draw) bool { return now.Before(d.at) || now.Sub(d.at) >= TAct })
	return e.drawn
}

// leftOf corrects what the game says there is of an input for s by what the last starts
// have taken of it. A collect since may have brought more; but a level to keep is not to be
// risked for that. For such a step all they took counts as not yet in what the game says: the
// pilot may have taken some out as well.
func (e *Engine) leftOf(s *step, said input) input {
	taken, first := 0.0, said.have
	for _, d := range e.recentDraws() {
		if d.old && s.Keep == 0 {
			continue
		}
		for _, in := range d.inputs {
			if in.key == said.key {
				said.have = max(0, min(said.have, in.have))
				taken += in.perRun * d.runs
			} else if s.Keep > 0 && !apart([]input{in}, []input{said}) {
				said.have = 0 // How much of it that was is not known.
			}
		}
	}
	if s.Keep > 0 {
		said.have = min(said.have, max(0, first-taken))
	}
	return said
}

// inputOf reads an input of list_recipes.
func inputOf(name string, typeID json.RawMessage, have, perRun float64, listed bool, stacks []string) input {
	in := input{key: name, have: have, perRun: perRun, told: listed && (len(stacks) > 0 || have == 0), stacks: map[string]bool{}}
	if id, ok := idText(typeID); ok {
		in.key = id
	}
	for _, id := range stacks {
		in.stacks[id] = true
	}
	return in
}

// coveredBy is how many runs there is input for.
func coveredBy(covered int, in input) int {
	if in.perRun <= 0 {
		return covered
	}
	return min(covered, int(math.Floor(in.have/in.perRun+1e-9)))
}

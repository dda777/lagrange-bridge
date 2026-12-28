// Package engine decides, tick by tick, which finished jobs to collect and which
// jobs to start in the pilot's production modules.
//
// What happened is judged by the state of the game, not by the replies to
// actions: a reply can be lost while the job has started. The package never
// sleeps, starts no goroutine and writes no log.
package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/observe"
)

const (
	// Tick is how often the caller is expected to call Engine.Tick.
	Tick = 7 * time.Second
	// TStack is the least time between two stack_all.
	TStack = 600 * time.Second
	// TReplan is the age at which a plan is asked for again.
	TReplan = 300 * time.Second
	// TRecheck is how long a check of the input holds while the cargo does not
	// change, and how long a refused step rests, see wrongStacks.
	TRecheck = 60 * time.Second
	// TUnknownMax is the longest rest of a step whose module the game does not
	// know. The first one is TRecheck, and each is twice as long as the last.
	TUnknownMax = 10 * time.Minute
	// TIdle is how long a module may stay free although there is work for it.
	TIdle = 120 * time.Second
	// TStuck is how long a job may be overdue, or a step may wait for input.
	TStuck = 600 * time.Second
	// TAct is the least time between two actions if there is one in a tick, see
	// Config.ActionsPerTick: the client freezes on each.
	TAct = 15 * time.Second
	// TCalm is the pause after a call without an answer. It doubles up to TCalmMax.
	TCalm    = 30 * time.Second
	TCalmMax = 120 * time.Second
	// TAlert is the least time between two decisions about the same trouble.
	TAlert = 600 * time.Second

	// replanSoon replaces TReplan when the plan is known to be out of date.
	replanSoon = 30 * time.Second
	// planLife is the age from which a plan starts no more jobs.
	planLife = 2 * TReplan
	// DefaultMaxChecksPerTick: see Config.
	DefaultMaxChecksPerTick = 4
	// maxGap between two ticks: the clock was changed or the computer slept.
	maxGap = 10 * time.Minute
	// maxErrors failures of a command in a row are reported.
	maxErrors = 3
)

// Kinds of decisions.
const (
	Collected        = "collected"
	Started          = "started"
	StartUnconfirmed = "start_unconfirmed"
	StackRefused     = "stack_refused"
	ForeignJob       = "foreign_job"
	WaitingInput     = "waiting_input"
	CargoFull        = "cargo_full"
	Replanned        = "replanned"
	Stuck            = "stuck"
	Errors           = "errors"
	DroppedStep      = "dropped_step"
	RefusedStart     = "refused_start"
	NoPlan           = "no_plan"
	BudgetSpent      = "budget"
	// WaitingPilot: work stands still until Control.Resume rises or Control.Goal
	// changes. Reason says why. A stop that ends by itself is never one.
	WaitingPilot = "waiting_pilot"
	// WaitingOver: the stop of the last WaitingPilot with the same Reason, and the
	// same Recipe, has ended: by the pilot, or because the old modules are back.
	WaitingOver = "waiting_over"
)

// Reasons of WaitingPilot and WaitingOver.
const (
	// ReasonBudget: Recipe may start no more runs for this goal.
	ReasonBudget = "budget"
	// ReasonAway: every module is another one than before, as in another ship.
	ReasonAway = "away"
)

// ReasonExcluded, of a Stuck: a finished job of the engine lies in a module it is
// told to leave alone. Nothing is wrong.
const ReasonExcluded = "excluded"

// ReasonNoRoom, of a CargoFull: the output waits in its module until a reading shows
// more room in the hold, the pilot asks to go on, or some time has passed, see NoRoom.
const ReasonNoRoom = "no_room"

// Decision is one entry of the feed shown to the pilot. Text holds no error
// texts of the system, which may name local paths.
type Decision struct {
	At       time.Time
	Kind     string
	ModuleID string
	// Recipe is a name of the game's: that of the recipe, or of what it makes. The two
	// can differ, RecipeID does not.
	Recipe   string
	RecipeID string
	// Product is what the site calls the work: the item the recipe makes, or the one it
	// takes apart. It is for the lines shown here, and empty if it is not known.
	Product string
	Runs    int
	Text    string
	// Reason is for programs, see ReasonBudget, ReasonExcluded and ReasonNoRoom. It is empty for
	// other decisions.
	Reason string
	// Resume is the last Control.Resume the engine had seen. A WaitingPilot with
	// less than the pilot's last one is out of date.
	Resume uint64
}

// States of Control. Any other state stands for StateIdle.
const (
	StateRunning = "running"
	StatePaused  = "paused"
	StateIdle    = "idle"
)

// Control is what the pilot allows at the moment.
type Control struct {
	// State is StateRunning, StatePaused (reads only) or StateIdle (no calls).
	State string
	// Excluded holds the ids of the modules the engine must leave alone.
	Excluded map[string]bool
	// Only, if not empty, holds the ids of the only modules the engine may start
	// jobs in and collect from. Excluded still applies to them. Empty means every
	// module that is listed. While it is set the cargo is not stacked: that would
	// change more than these modules.
	Only []string
	// Goal names the version of the goal. When it differs from the last one, the
	// budget and the plan start anew. While it is empty there is no goal: jobs are
	// collected and none is started. That is not a change of the goal.
	Goal string
	// Resume is a counter: the caller increases it when the pilot asks to go on.
	// That ends the stops after lost actions, and the waits for room in the hold. If the budget of a recipe is used up
	// at that moment, the next plan that has it may start its runs of that recipe once
	// more; the other budgets stay. A change of State does neither. A lower value
	// than before only is what the next increase is counted from.
	// If the engine waits because every module is another one than before, as in
	// another ship, an increase of Resume or a new Goal lets it work there.
	// At home an increase of Resume ends the wait for the jobs seen in another ship
	// that the engine did not start. A job seen there later is waited for again.
	Resume uint64
}

type Clock interface{ Now() time.Time }

type Config struct {
	// UnconfirmedFor is how long after a start without an answer its job may
	// still appear. DefaultUnconfirmedFor if not set.
	UnconfirmedFor time.Duration
	// HoldFor is the least time for which a lost start keeps its recipe from
	// being started again, whatever the readings say. It is for a caller whose
	// calls are executed elsewhere: a call without an answer may still run later.
	// Then set it to UnconfirmedFor. A longer HoldFor extends UnconfirmedFor. 0
	// is right if the end of a call is known here.
	HoldFor time.Duration
	// OutOfSightFor is how long a job, whoever started it, or a start that brought no
	// answer is still counted on while its module is not listed. The time runs from the
	// first reading without the module, or from the finish time of the job if that
	// is later. For such a start the time its job takes, if known, is added.
	// DefaultOutOfSightFor if not set, and at least UnconfirmedFor.
	OutOfSightFor time.Duration
	// GoneAfter is how many good readings in a row must show a module without its
	// job, finished or not, before the job counts as collected or cancelled. As many
	// must show the module of a start without an answer free before its work may start
	// again, and as many without a module are needed to give up what is in it. They
	// are counted and not timed: Tick is not meant to be called much more often than
	// every Tick. DefaultGoneAfter if not set.
	GoneAfter int
	// MaxChecksPerTick is how many calls of list_recipes a tick may make. The steps
	// of the plan take turns. DefaultMaxChecksPerTick if not set.
	MaxChecksPerTick int
	// ActionsPerTick is how many actions may follow from one reading, see round. 0, the
	// default, stands for twice the modules the engine is allowed in; more than
	// MaxActionsPerTick are never made. 1 is the pace of a client that needs its rest: one
	// action, and the next one TAct later after a new reading.
	ActionsPerTick int
	// ActionPause is the least time between two actions of a round. DefaultActionPause if
	// not set.
	ActionPause time.Duration
	// MaxLostActions is how many calls of one command (start_job, collect_output
	// or stack_all) in a row may bring no answer before that command stops for
	// LostActionsPause. A change of Control.Goal or Control.Resume ends the stop
	// sooner. The defaults are 3 and 10 min.
	MaxLostActions   int
	LostActionsPause time.Duration
	// A goal may start at most planned runs * BudgetFactor + BudgetSlack of a
	// recipe, whatever later plans say. The defaults are 1.5 and 1.
	BudgetFactor float64
	BudgetSlack  int
	// Persist, if set, stores the state for Restore. It is called on every
	// change, and before a start_job with the attempt already in it. If it fails
	// then, the job is not started.
	Persist func(State) error
	// AdoptRunning is the pilot's explicit choice to adopt the jobs started by
	// hand that are there at the first reading. Otherwise they are foreign.
	AdoptRunning bool
}

// Engine is used from one goroutine only. GP, Planner, Clock and Control are
// required; the state is empty at first and lives as long as the Engine.
type Engine struct {
	GP      gp.Caller
	Planner Planner
	Clock   Clock
	Emit    func(Decision)
	Control func() Control
	// Writer, if set, is asked before every action whether the game wants the
	// single writer to be claimed.
	Writer Writer
	Config Config

	// Accounting, by module id.
	seen         map[string]seenJob // the job of the last reading
	own          map[string]string  // the last job started here
	foreign      map[string]string  // the last foreign job reported
	collected    map[string]string  // the last job reported as collected
	lostCollect  map[string]string  // the last job collected without an answer
	unconfirmed  map[string][]Attempt
	jobs         map[string]KnownJob // not collected yet, ours or not
	missingSince map[string]time.Time
	lacking      map[string]int         // readings in a row without the known job in its module
	uncounted    map[string]observe.Job // by module: known, not in the last plan because their output is not known
	unlisted     map[string]int         // readings in a row without the module, for one in missingSince
	lastRead     time.Time              // the last good reading
	gaveUp       bool                   // something out of sight was given up in this tick
	restored     bool                   // no reading since Restore
	letGo        map[string]bool        // modules with a job that is not waited for if it is in another ship
	stoodAside   map[string]bool        // modules out of sight with attempts, and the engine was kept out since
	saved        State                  // as Config.Persist last took it
	observed     bool                   // the industry was read at least once
	allowed      Control                // Excluded and Only at the last good reading

	// Place, see locate.
	home       []string   // the modules of the last good reading there, sorted
	here       []string   // the modules of the last good reading that had any
	ships      [][]string // the modules that belong together, see join; the oldest first
	away       bool       // the last good reading was not of home
	goOn       bool       // the pilot asked to go on while away
	told       bool       // a WaitingPilot has said so
	toldBefore bool       // but not in this run of the program

	// Spending, by recipe id, since the goal changed.
	started   map[string]int
	budget    map[string]int
	budgetSet bool
	spent     map[string]bool   // reported
	exhausted map[string]string // the recipes with no runs left, and their names
	waits     map[string]bool   // of them, those announced by a WaitingPilot
	rearmed   map[string]bool   // the next plan that has them raises their budget
	raised    map[string]bool   // their budget is one the pilot has asked for
	again     map[string]bool   // announced by the last run of the program, and not yet by this one

	// Plan.
	steps      []*step
	counted    map[string]string // by module: the jobs the plan counts on, and those taken off it
	asked      time.Time         // when a plan was last asked for; zero asks at once
	made       time.Time         // when the plan now in use was asked for
	planned    bool
	replanDue  bool
	incomplete bool // the plan leaves out work that is still to be done
	announced  bool // a plan was reported
	clean      bool // no job was there when the plan was made

	// Choice of the next action.
	checks       map[checkKey]check
	checksAsked  map[checkKey]time.Time // when each was last asked for
	granted      map[checkKey]bool      // those this tick may ask for
	drawn        []draw                 // what the last starts took
	cargoVersion int
	memos        map[stepKey]*memo
	// noStacks: by recipe, the game has refused a start for the stacks it named. It is
	// only about how a start is sent, holds for the goal, and is not part of State.
	noStacks     map[string]bool
	next         string // the module whose turn it is
	collectAfter map[string]time.Time
	products     map[string]string    // by recipe id, see Decision.Product
	noRoom       map[string]NoRoom    // by module: its output did not fit into the hold
	roomShown    float64              // the free room in the last reading of the cargo
	cargoAsked   time.Time            // when the cargo was last asked for
	free         map[string]time.Time // has had steps and no job since
	startable    map[string]time.Time // has had work and input and no job since
	watched      map[string]seenJob   // the job as first seen

	// Pace.
	acted         time.Time
	round         *round    // open: more actions may follow from its reading
	quick         bool      // the next action may follow the last one after ActionPause
	eager         bool      // see Eager
	last          outcome   // of the last action
	planUsed      bool      // a job was started from the plan in use
	counts        bool      // the last reading counts for GoneAfter
	countedAt     time.Time // the last one that did
	stacked       time.Time
	stackDenied   bool      // the program may not stack
	unsaved       *Decision // the start of this tick, until the state is saved
	calmUntil     time.Time // no action before
	calm          time.Duration
	heldUntil     time.Time            // see HoldUntil
	lostInRow     map[string]int       // by command
	stoppedUntil  map[string]time.Time // by command
	readCalmUntil time.Time            // no call at all before
	readCalm      time.Duration
	releaseOwed   bool      // a claim of ours may be left
	idle          bool      // no more actions in this tick
	halted        bool      // no more calls in this tick
	state         string    // of the last Control
	goal          string    // of the last Control
	resumed       uint64    // of the last Control
	lastTick      time.Time // when it ended
	tickAt        time.Time // when this one began
	failures      map[string]int
	alerted       map[string]time.Time
}

// now is the wall clock. The monotonic part of a time is dropped: on Linux it
// stands still while the computer sleeps, and Sub and Before go by it.
func (e *Engine) now() time.Time { return e.Clock.Now().Round(0) }

func (e *Engine) init() {
	if e.seen != nil {
		return
	}
	e.seen = map[string]seenJob{}
	e.own = map[string]string{}
	e.foreign = map[string]string{}
	e.collected = map[string]string{}
	e.started = map[string]int{}
	e.budget = map[string]int{}
	e.spent = map[string]bool{}
	e.exhausted = map[string]string{}
	e.waits = map[string]bool{}
	e.rearmed = map[string]bool{}
	e.raised = map[string]bool{}
	e.again = map[string]bool{}
	e.lostInRow = map[string]int{}
	e.stoppedUntil = map[string]time.Time{}
	e.lostCollect = map[string]string{}
	e.unconfirmed = map[string][]Attempt{}
	e.jobs = map[string]KnownJob{}
	e.missingSince = map[string]time.Time{}
	e.lacking = map[string]int{}
	e.uncounted = map[string]observe.Job{}
	e.unlisted = map[string]int{}
	e.letGo = map[string]bool{}
	e.stoodAside = map[string]bool{}
	e.counted = map[string]string{}
	e.checks = map[checkKey]check{}
	e.checksAsked = map[checkKey]time.Time{}
	e.granted = map[checkKey]bool{}
	e.memos = map[stepKey]*memo{}
	e.noStacks = map[string]bool{}
	e.collectAfter = map[string]time.Time{}
	e.noRoom = map[string]NoRoom{}
	e.products = map[string]string{}
	e.failures = map[string]int{}
	e.alerted = map[string]time.Time{}
	e.resetTimers()
	e.saved = e.Snapshot()
}

// resetTimers forgets how long things have been waiting.
func (e *Engine) resetTimers() {
	e.free = map[string]time.Time{}
	e.startable = map[string]time.Time{}
	e.watched = map[string]seenJob{}
}

// follow takes over what the pilot changed since the last tick.
func (e *Engine) follow(c Control) {
	pressed := c.Resume > e.resumed
	e.resumed = c.Resume // First: the decisions below name it.
	if c.Goal != "" && c.Goal != e.goal {
		e.goal = c.Goal
		clear(e.noStacks)
		e.dropPlan()
		e.endStops()
		e.clearBudget()
		e.goOn = e.away
	}
	if pressed {
		e.endStops()
		clear(e.noRoom)
		e.rearm()
		e.asked = time.Time{}
		e.goOn = e.away
		if !e.away {
			e.letGoOthers()
		}
	}
	// While nobody watched, the pilot may have done anything.
	if e.state != StateRunning && c.State != e.state {
		e.dropPlan()
	}
	e.state = c.State
}

// dropPlan makes the engine plan before the next start.
func (e *Engine) dropPlan() {
	e.steps, e.planned, e.asked = nil, false, time.Time{}
}

// fresh reports whether there is a plan young enough to start jobs from.
func (e *Engine) fresh(now time.Time) bool {
	return e.planned && now.Sub(e.made) < planLife
}

func (e *Engine) readControl() Control {
	if e.Control == nil {
		return Control{State: StateIdle, Goal: e.goal, Resume: e.resumed}
	}
	control := e.Control()
	if control.State != StateRunning && control.State != StatePaused {
		control.State = StateIdle
	}
	return control
}

// Tick does at most one action. It never waits: an action whose time has not come is
// left to a later call, see NotBefore. As a rule it reads the production first; while a
// round is open, see Eager, it goes on from the reading the round has. done
// means the goal is reached and every module is free. In another ship the engine
// only reads, until the pilot asks to go on there, see Control.Resume.
// An error means the production could not be read or ctx is done; the caller
// may tick less often while it lasts.
func (e *Engine) Tick(ctx context.Context) (done bool, err error) {
	e.init()
	now := e.now()
	e.tickAt = now
	jumped := e.clockJumped(now)
	defer func() {
		e.saveAfterTick()
		e.lastTick = e.now()
	}()
	control := e.readControl()
	e.follow(control)
	open := e.round
	e.round, e.eager = nil, false
	running := control.State == StateRunning
	aimless := control.Goal == ""
	if running {
		e.reportWaiting() // Of an earlier run of the program.
	}
	e.standAside(control)
	if !running {
		e.resetTimers()
		if control.State != StatePaused {
			return false, ctx.Err()
		}
	}
	if now.Before(e.readCalmUntil) {
		return false, ctx.Err()
	}
	e.idle, e.halted, e.gaveUp = false, false, false
	if open != nil && !jumped && open.holds(control, now) {
		e.round = open
		return false, cmp.Or(e.advance(ctx, now), ctx.Err())
	}
	// A plan that is due needs a cargo that has settled.
	e.quick = e.quick && !e.planDue(now)

	industry, modules, err := e.readIndustry(ctx)
	if err != nil {
		return false, err
	}
	if !maps.Equal(e.allowed.Excluded, control.Excluded) || !slices.Equal(e.allowed.Only, control.Only) {
		e.replanDue = true
	}
	e.allowed = Control{Excluded: maps.Clone(control.Excluded), Only: slices.Clone(control.Only)}
	e.takeOver(modules, now)
	if running && aimless {
		e.alert("no_goal", Decision{Kind: NoPlan, Text: "no goal"})
	}
	if e.away {
		if running {
			e.reportAway(modules)
		}
		return false, ctx.Err()
	}
	if running && !jumped && !aimless && e.stack(ctx, now) {
		return false, ctx.Err()
	}
	e.dropUnknown(modules, true)
	asked := !aimless && !e.settling(now) && e.replan(ctx, industry, modules, now)
	// A planner that failed is asked again at the usual pace.
	e.eager = asked && e.batches() && e.planned && e.made.Equal(now)
	// Asking for a plan takes long, and the reading is old by then: the actions
	// are left to the next tick.
	if running && !asked {
		e.watch(modules, now)
		e.watchHold(ctx, modules, now)
		if e.batches() {
			e.round = e.newRound(control, modules, now)
			err = e.advance(ctx, now)
		} else {
			e.work(ctx, modules, now, aimless)
		}
	}
	if err := cmp.Or(err, ctx.Err()); err != nil {
		return false, err
	}
	return !aimless && e.fresh(now) && e.finished(modules), nil
}

// clockJumped asks for a new plan after a jump of the clock. After a jump back,
// times that are now in the future must not stop the engine until they come.
func (e *Engine) clockJumped(now time.Time) bool {
	if e.lastTick.IsZero() || !now.Before(e.lastTick) && now.Sub(e.lastTick) <= maxGap {
		return false
	}
	e.asked = time.Time{}
	if now.Before(e.lastTick) {
		e.turnBack(now)
		for id, known := range e.jobs {
			known.Due = known.Due.Add(now.Sub(e.lastTick))
			e.jobs[id] = known
		}
	}
	return true
}

func (e *Engine) turnBack(now time.Time) {
	limit := func(at *time.Time, latest time.Time) {
		if at.After(latest) {
			*at = latest
		}
	}
	limit(&e.acted, now)
	limit(&e.stacked, now)
	limit(&e.cargoAsked, now)
	for id, n := range e.noRoom {
		limit(&n.At, now)
		e.noRoom[id] = n
	}
	limit(&e.calmUntil, now.Add(TCalmMax))
	limit(&e.heldUntil, now.Add(e.unconfirmedFor()))
	for command, until := range e.stoppedUntil {
		limit(&until, now.Add(e.lostActionsPause()))
		e.stoppedUntil[command] = until
	}
	for id, at := range e.missingSince {
		limit(&at, now)
		e.missingSince[id] = at
	}
	limit(&e.readCalmUntil, now.Add(TCalmMax))
	for _, list := range e.unconfirmed {
		for i := range list {
			limit(&list[i].At, now)
		}
	}
	for _, m := range e.memos {
		limit(&m.rest, now.Add(TRecheck))
	}
	if e.made.After(now) {
		e.planned = false
	}
	clear(e.checks)
	clear(e.checksAsked)
	clear(e.collectAfter)
	clear(e.alerted)
	e.resetTimers()
}

// finished trusts only an empty plan that was made while no job was there: the
// planner counts on the output of the jobs it sees.
func (e *Engine) finished(modules []module) bool {
	for _, m := range modules {
		if _, busy := e.seen[m.ID]; busy {
			return false
		}
	}
	for _, known := range e.jobs { // Also of a module not listed at the moment.
		if !known.GivenUp {
			return false
		}
	}
	if len(e.unconfirmed) > 0 || !e.planned || len(e.steps) > 0 || e.incomplete {
		return false
	}
	if !e.clean {
		e.replanDue = true
	}
	return !e.replanDue
}

func (e *Engine) emit(d Decision) {
	if e.Emit != nil {
		d.At, d.Resume, d.Product = e.now(), e.resumed, e.products[d.RecipeID]
		e.Emit(d)
	}
}

// Called gives the name for the lines shown to the pilot. recipe is what the game calls
// the recipe: often another item than the one it makes.
func (e *Engine) Called(recipeID, recipe string) string {
	return cmp.Or(e.products[recipeID], recipe)
}

// alert emits d unless a decision with the same key was emitted within TAlert.
func (e *Engine) alert(key string, d Decision) {
	now := e.now()
	if at, ok := e.alerted[key]; ok && now.Sub(at) < TAlert {
		return
	}
	e.alerted[key] = now
	e.emit(d)
}

// planDue reports whether it is time to ask for a plan.
func (e *Engine) planDue(now time.Time) bool {
	wait := TReplan
	if e.replanDue {
		wait = replanSoon
	}
	return e.asked.IsZero() || now.Sub(e.asked) >= wait
}

func (e *Engine) replan(ctx context.Context, industry json.RawMessage, modules []module, now time.Time) (asked bool) {
	if e.halted || !e.planDue(now) {
		return false
	}
	e.asked = now
	plan, ok, halted := e.askPlanner(ctx, industry)
	if !ok {
		// Counted from the answer: a planner that is slow to fail would otherwise
		// be asked in every tick, and no tick would act.
		e.replanDue, e.asked = true, e.now()
		if ctx.Err() == nil && !halted {
			e.alert("planner", Decision{Kind: Errors, Text: "no new plan, the previous one stays"})
		}
		return true
	}
	before := e.openSteps()
	e.steps = nil
	for _, s := range plan.Steps {
		if s.Name == "" {
			s.Name = s.RecipeID
		} else {
			e.products[s.RecipeID] = s.Name
		}
		if s.Runs < 1 {
			plan.Incomplete = true
		} else {
			e.steps = append(e.steps, &step{Step: s, left: s.Runs})
		}
	}
	e.planned, e.replanDue, e.made, e.planUsed = true, false, now, false
	e.incomplete = plan.Incomplete || plan.Skipped > 0 || len(plan.Missing) > 0
	e.setBudget()
	e.clean = true
	clear(e.counted)
	for _, m := range modules {
		if m.Job != nil {
			e.clean = false
			e.counted[m.ID] = m.Job.ID
		}
	}
	for id, known := range e.jobs {
		if !known.GivenUp {
			e.clean = false
			e.counted[id] = known.JobID // For one of unknown output, see correct.
		}
	}
	e.dropUnknown(modules, false)
	if e.announced && slices.Equal(before, e.openSteps()) {
		return true
	}
	e.announced = true
	text := plan.Summary
	if len(plan.Missing) > 0 {
		text = strings.TrimSpace(text + " Missing: " + strings.Join(plan.Missing, ", ") + ".")
	}
	e.emit(Decision{Kind: Replanned, Text: text})
	return true
}

// openSteps lists the work left, to tell whether a new plan changes it.
func (e *Engine) openSteps() (open []openStep) {
	for _, s := range e.steps {
		if s.left > 0 {
			open = append(open, openStep{s.key(), s.left})
		}
	}
	return open
}

type openStep struct {
	key  stepKey
	left int
}

// askPlanner reports in halted that production has been switched off meanwhile.
func (e *Engine) askPlanner(ctx context.Context, industry json.RawMessage) (plan Plan, ok, halted bool) {
	cargo, ok := e.readCargo(ctx)
	if !ok {
		return Plan{}, false, false
	}
	industry, err := e.forPlanner(industry)
	if err != nil {
		return Plan{}, false, false
	}
	plan, err = e.Planner.Plan(ctx, cargo, industry)
	return plan, err == nil, errors.Is(err, ErrHalted)
}

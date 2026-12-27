// Package engine decides, tick by tick, which finished jobs to collect and which
// jobs to start in the pilot's production modules.
//
// What happened is judged by the state of the game, not by the replies to
// actions: a reply can be lost while the job has started. The package never
// sleeps, starts no goroutine and writes no log.
package engine

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

const (
	// Tick is how often the caller is expected to call Engine.Tick.
	Tick = 7 * time.Second
	// TStack is the least time between two stack_all.
	TStack = 600 * time.Second
	// TReplan is the age at which a plan is asked for again.
	TReplan = 300 * time.Second
	// TRecheck is how long a check of the input holds while the cargo does not
	// change, and how long a refused step rests.
	TRecheck = 60 * time.Second
	// TIdle is how long a module may stay free although there is work for it.
	TIdle = 120 * time.Second
	// TStuck is how long a job may be overdue, or a step may wait for input.
	TStuck = 600 * time.Second
	// TAct is the least time between two actions: the client freezes on each.
	TAct = 15 * time.Second
	// TCalm is the pause after a call without an answer. It doubles up to TCalmMax.
	TCalm    = 30 * time.Second
	TCalmMax = 120 * time.Second
	// TAlert is the least time between two decisions about the same trouble.
	TAlert = 600 * time.Second

	// replanSoon replaces TReplan when the plan is known to be out of date.
	replanSoon = 30 * time.Second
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
)

// Decision is one entry of the feed shown to the pilot. Text holds no error
// texts of the system, which may name local paths.
type Decision struct {
	At       time.Time
	Kind     string
	ModuleID string
	Recipe   string
	Runs     int
	Text     string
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
}

type Clock interface{ Now() time.Time }

type Config struct {
	// UnconfirmedFor is how long after a start without an answer its job may
	// still appear. DefaultUnconfirmedFor if not set.
	UnconfirmedFor time.Duration
	// MaxLostActions is how many actions in a row may bring no answer before all
	// actions stop for LostActionsPause. The pilot ends the stop sooner by a
	// change of Control.State or of the goal. The defaults are 3 and 10 min.
	MaxLostActions   int
	LostActionsPause time.Duration
	// AdoptRunning takes over the jobs of this pilot that are there at the first
	// reading. Otherwise they are foreign.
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
	seen        map[string]seenJob // the job of the last reading
	own         map[string]string  // the last job started here
	foreign     map[string]string  // the last foreign job reported
	collected   map[string]string  // the last job reported as collected
	lostCollect map[string]string  // the last job collected without an answer
	unconfirmed map[string][]Attempt
	observed    bool // the industry was read at least once
	excluded    map[string]bool

	// Plan.
	steps      []*step
	plannedAt  time.Time
	made       time.Time // when the plan now in use was asked for
	planned    bool
	replanDue  bool
	incomplete bool // the plan leaves out work that is still to be done
	clean      bool // no job was there when the plan was made

	// Choice of the next action.
	checks       map[checkKey]check
	cargoVersion int
	memos        map[stepKey]*memo
	next         string // the module whose turn it is
	collectAfter map[string]time.Time
	free         map[string]time.Time // has had steps and no job since
	startable    map[string]time.Time // has had work and input and no job since
	watched      map[string]seenJob   // the job as first seen

	// Pace.
	acted         time.Time
	stacked       time.Time
	calmUntil     time.Time // no action before
	calm          time.Duration
	lostInRow     int
	readCalmUntil time.Time // no call at all before
	readCalm      time.Duration
	releaseOwed   bool   // a claim of ours may be left
	idle          bool   // no more actions in this tick
	halted        bool   // no more calls in this tick
	state         string // of the last Control
	failures      map[string]int
	alerted       map[string]time.Time
}

func (e *Engine) init() {
	if e.seen != nil {
		return
	}
	e.seen = map[string]seenJob{}
	e.own = map[string]string{}
	e.foreign = map[string]string{}
	e.collected = map[string]string{}
	e.lostCollect = map[string]string{}
	e.unconfirmed = map[string][]Attempt{}
	e.checks = map[checkKey]check{}
	e.memos = map[stepKey]*memo{}
	e.collectAfter = map[string]time.Time{}
	e.failures = map[string]int{}
	e.alerted = map[string]time.Time{}
	e.resetTimers()
}

// resetTimers forgets how long things have been waiting.
func (e *Engine) resetTimers() {
	e.free = map[string]time.Time{}
	e.startable = map[string]time.Time{}
	e.watched = map[string]seenJob{}
}

// GoalChanged drops the steps of the old goal; the next tick asks for a plan.
func (e *Engine) GoalChanged() {
	e.steps, e.planned, e.plannedAt = nil, false, time.Time{}
	e.resume()
}

// Tick reads the production once and does at most one action. It never waits: an action whose time has not come is left to a later
// tick, see NotBefore. done means the goal is reached and every module is free.
// An error means the production could not be read or ctx is done; the caller
// may tick less often while it lasts.
func (e *Engine) Tick(ctx context.Context) (done bool, err error) {
	e.init()
	control := Control{State: StateIdle}
	if e.Control != nil {
		control = e.Control()
	}
	if control.State != StateRunning && control.State != StatePaused {
		control.State = StateIdle
	}
	if e.state != "" && e.state != control.State {
		e.resume()
	}
	e.state = control.State
	running := control.State == StateRunning
	if !running {
		e.resetTimers()
		if control.State != StatePaused {
			return false, ctx.Err()
		}
	}
	now := e.Clock.Now()
	if now.Before(e.readCalmUntil) {
		return false, ctx.Err()
	}
	e.idle, e.halted = false, false

	industry, modules, err := e.readIndustry(ctx)
	if err != nil {
		return false, err
	}
	if !maps.Equal(e.excluded, control.Excluded) {
		e.excluded, e.replanDue = maps.Clone(control.Excluded), true
	}
	e.account(modules, now)
	if running {
		e.stack(ctx, now)
	}
	e.dropUnknown(modules, true)
	asked := e.replan(ctx, industry, modules, now)
	e.dropUnknown(modules, false)
	// Asking for a plan takes long, and the reading is old by then: the actions
	// are left to the next tick.
	if running && !asked {
		e.watch(modules, now)
		e.work(ctx, modules, now)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return e.finished(modules), nil
}

// finished trusts only an empty plan that was made while no job was there: the
// planner counts on the output of the jobs it sees.
func (e *Engine) finished(modules []module) bool {
	for _, m := range modules {
		if _, busy := e.seen[m.ID]; busy {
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
		d.At = e.Clock.Now()
		e.Emit(d)
	}
}

// alert emits d unless a decision with the same key was emitted within TAlert.
func (e *Engine) alert(key string, d Decision) {
	now := e.Clock.Now()
	if at, ok := e.alerted[key]; ok && now.Sub(at) < TAlert {
		return
	}
	e.alerted[key] = now
	e.emit(d)
}

func (e *Engine) replan(ctx context.Context, industry json.RawMessage, modules []module, now time.Time) (asked bool) {
	wait := TReplan
	if e.replanDue {
		wait = replanSoon
	}
	if e.halted || !e.plannedAt.IsZero() && now.Sub(e.plannedAt) < wait {
		return false
	}
	e.plannedAt = now
	plan, ok := e.askPlanner(ctx, industry)
	if !ok {
		e.replanDue = true
		if ctx.Err() == nil {
			e.alert("planner", Decision{Kind: Errors, Text: "no new plan, the previous one stays"})
		}
		return true
	}
	e.steps = nil
	for _, s := range plan.Steps {
		if s.Runs > 0 {
			e.steps = append(e.steps, &step{Step: s, left: s.Runs})
		}
	}
	e.planned, e.replanDue, e.made = true, false, now
	e.incomplete = plan.Incomplete || plan.Skipped > 0 || len(plan.Missing) > 0
	e.clean = true
	for _, m := range modules {
		if m.Job != nil {
			e.clean = false
		}
	}
	text := plan.Summary
	if len(plan.Missing) > 0 {
		text = strings.TrimSpace(text + " Missing: " + strings.Join(plan.Missing, ", ") + ".")
	}
	e.emit(Decision{Kind: Replanned, Text: text})
	return true
}

func (e *Engine) askPlanner(ctx context.Context, industry json.RawMessage) (Plan, bool) {
	cargo := e.call(ctx, "list_cargo", nil)
	var shape struct {
		Items []json.RawMessage `json:"items"`
	}
	if cargo.outcome != executed || json.Unmarshal(cargo.reply.Raw, &shape) != nil || shape.Items == nil {
		return Plan{}, false
	}
	industry, err := withoutExcluded(industry, e.excluded)
	if err != nil {
		return Plan{}, false
	}
	plan, err := e.Planner.Plan(ctx, cargo.reply.Raw, industry)
	return plan, err == nil
}

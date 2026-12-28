package produce

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

// pausedTick is the pace while the site has paused production: the engine then
// only keeps an eye on the jobs.
const pausedTick = 15 * time.Second

// Unit is all of production the main loop deals with.
type Unit struct {
	Gate *Gate
	Feed *Feed
	// Caller is the way of every action to the game.
	Caller *Caller
	// Engine is nil unless it runs in this bridge.
	Engine *Local

	stop string // the stop reported last
	// hinted and strayed: what was said last about the flags of this run.
	hinted  string
	strayed bool
	held    bool // and that starts are held
	noLoot  bool // and that the link does not permit --loot
}

// Report tells the pilot, once, why production has stopped although it is on.
func (u *Unit) Report() {
	u.Gate.CheckLink(linkFor)
	v := u.Gate.verdict()
	if u.Gate.stray && !u.strayed {
		u.Feed.Note(strayText + " (" + strings.Join(u.Gate.Only, ", ") + "), nothing is produced")
	}
	u.strayed = u.Gate.stray
	if v.held && !u.held {
		u.Feed.Note(v.why)
	}
	u.held = v.held
	noLoot := u.Gate.Loot && !u.Gate.lootLinked
	if noLoot && !u.noLoot {
		u.Feed.Note("nothing is picked up: " + u.Gate.lootLinkWhy())
	}
	u.noLoot = noLoot
	// A stop that is told below names the flag by itself.
	if hint := u.Gate.hint(); hint != u.hinted {
		if u.hinted = hint; hint != "" && v.stop == "" {
			u.Feed.Note(hint)
		}
	}
	if v.stop == "" {
		if u.stop != "" && v.why == "" {
			u.Feed.Note("goes on")
		}
		u.stop = ""
		return
	}
	if v.why != u.stop {
		u.stop = v.why
		if v.why == u.Gate.Broken && u.Gate.Detail != "" {
			u.Feed.Note(u.Gate.Detail)
		}
		u.Feed.Add(engine.Decision{Kind: v.stop, Text: v.why})
	}
}

// Name is the engine a snapshot tells of.
func (u *Unit) Name() string {
	if !u.Gate.Local {
		return "none"
	}
	return u.Gate.Engine
}

func (u *Unit) Status() *Status {
	s := u.Gate.status()
	s.Last = u.Feed.last
	if u.Engine != nil && u.Gate.verdict().why == "" && !u.Gate.stray && !u.Gate.blocked {
		s.Engine = u.Engine.waiting()
	}
	return &s
}

// Local is an engine of this process: the one inside the bridge, or that of one
// pilot on the site.
type Local struct {
	engine *engine.Engine
	gate   *Gate
	caller *Caller
	clock  wallclock.Clock
	next   time.Time
	acted  time.Time // Caller.Acted after the last Tick
}

// NewLocal builds the engine around caller. saved is the state of the last run
// and config.Persist stores the next ones.
func NewLocal(caller *Caller, planner *Planner, feed *Feed, saved engine.State, config engine.Config) *Local {
	// HoldFor stays 0: a call has ended when gp returns.
	return newLocal(caller, planner, feed, saved, config, caller.Gate.Control)
}

// NewServer builds the engine of the site, whose calls a bridge executes. config
// says how long such a call may stay without an outcome. sync runs before the
// gate is asked: it takes over what the site has said meanwhile.
func NewServer(caller *Caller, planner *Planner, feed *Feed, saved engine.State, config engine.Config, sync func()) *Local {
	return newLocal(caller, planner, feed, saved, config, func() engine.Control {
		sync()
		return caller.Gate.Control()
	})
}

func newLocal(caller *Caller, planner *Planner, feed *Feed, saved engine.State, config engine.Config, control func() engine.Control) *Local {
	gate := caller.Gate
	l := &Local{gate: gate, caller: caller, clock: caller.Clock}
	l.engine = &engine.Engine{
		GP: caller, Planner: planner, Clock: caller.Clock, Control: control,
		Emit: func(d engine.Decision) {
			// Why there is no goal is said by Unit.Report.
			if v := gate.verdict(); d.Kind == engine.NoPlan && v.goal == "" && v.why != "" {
				return
			}
			feed.Add(d)
		},
		Config: config,
	}
	if caller.Writer != nil {
		l.engine.Writer = caller.Writer
	}
	l.engine.Restore(saved)
	return l
}

// Tick lets the engine work once: it does at most one action, and Next says when the one
// after it is due. It returns the engine's reading of the
// industry, or nil if it made none, and whether some call brought no answer.
func (l *Local) Tick(ctx context.Context) (reading *Reading, silent bool) {
	// The link is read before anything is decided, so that a keyring that keeps
	// the bridge waiting cancels the action.
	l.gate.fresh()
	l.gate.CheckLink(0)
	l.caller.begin()
	if l.caller.Acted() != l.acted { // The pilot has collected something meanwhile.
		l.engine.EndRound()
	}
	// Its error says no more than the reading does.
	_, _ = l.engine.Tick(ctx)
	l.acted = l.caller.Acted()
	now := l.clock.Now()
	if l.engine.Eager() {
		// More is to be done: the caller has its turn in between.
		l.next = now
		if at := l.engine.NotBefore(); at.After(now) {
			l.next = at
		}
		if latest := now.Add(engine.Tick); l.next.After(latest) {
			l.next = latest // Somebody has put off all actions.
		}
		return l.caller.reading, l.caller.silent
	}
	wait := engine.Tick
	if l.gate.verdict().state == engine.StatePaused {
		wait = pausedTick
	}
	l.next = now.Add(wait)
	if at := l.engine.NotBefore(); at.After(now) && at.Before(l.next) {
		l.next = at
	}
	return l.caller.reading, l.caller.silent
}

// waiting says what the engine does now that every layer lets it act: in another
// ship, or with a budget used up, it needs the pilot.
func (l *Local) waiting() (text string) {
	state := l.engine.Snapshot()
	if state.Away {
		return "waiting for you: the modules changed, this looks like another ship; press continue on the site to produce here"
	}
	rooms := 0
	for _, n := range state.NoRoom {
		if !n.Again {
			rooms++
		}
	}
	if rooms > 0 {
		defer func() { text += fmt.Sprintf("; finished jobs that wait for room in the hold: %d", rooms) }()
	}
	var spent []string
	for id, name := range state.Exhausted {
		if !state.Rearmed[id] {
			spent = append(spent, l.engine.Called(id, name))
		}
	}
	if len(spent) > 0 {
		slices.Sort(spent)
		return "producing, but these wait for you to press continue on the site, their budget is used up: " + strings.Join(spent, ", ")
	}
	return "producing"
}

// Actions is how many actions the engine does at most after one reading.
func (l *Local) Actions() int { return l.engine.MostActions() }

// Next is when the engine is to work again.
func (l *Local) Next() time.Time { return l.next }

// HoldUntil puts off every action, see engine.Engine.HoldUntil.
func (l *Local) HoldUntil(at time.Time) { l.engine.HoldUntil(at) }

// Hurry has the engine work at once: the pilot changed something.
func (l *Local) Hurry() { l.next = time.Time{} }

// Reads tells whether the engine reads the industry by itself.
func (l *Local) Reads() bool { return l.gate.Reads() }

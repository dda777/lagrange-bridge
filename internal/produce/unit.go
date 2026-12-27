package produce

import (
	"context"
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
}

// Report tells the pilot, once, why production has stopped although it is on.
func (u *Unit) Report() {
	u.Gate.CheckLink(linkFor)
	v := u.Gate.verdict()
	if u.Gate.stray && !u.strayed {
		u.Feed.Note(strayText + " (" + strings.Join(u.Gate.Only, ", ") + "), nothing is produced")
	}
	u.strayed = u.Gate.stray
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
	if u.Engine != nil && u.Gate.verdict().why == "" && !u.Gate.stray {
		s.Engine = u.Engine.waiting()
	}
	return &s
}

// Local is the engine inside the bridge.
type Local struct {
	engine *engine.Engine
	gate   *Gate
	caller *Caller
	clock  wallclock.Clock
	next   time.Time
}

// NewLocal builds the engine around caller. saved is the state of the last run
// and save stores the next ones.
func NewLocal(caller *Caller, planner *Planner, feed *Feed, saved engine.State, save func(engine.State) error) *Local {
	gate := caller.Gate
	l := &Local{gate: gate, caller: caller, clock: caller.Clock}
	l.engine = &engine.Engine{
		GP: caller, Planner: planner, Clock: caller.Clock, Control: gate.Control,
		Emit: func(d engine.Decision) {
			// Why there is no goal is said by Unit.Report.
			if d.Kind == engine.NoPlan && gate.verdict().goal == "" {
				return
			}
			feed.Add(d)
		},
		// HoldFor stays 0: a call has ended when gp returns.
		Config: engine.Config{Persist: save},
	}
	if caller.Writer != nil {
		l.engine.Writer = caller.Writer
	}
	l.engine.Restore(saved)
	return l
}

// Tick lets the engine work once. It returns the engine's reading of the
// industry, or nil if it made none, and whether some call brought no answer.
func (l *Local) Tick(ctx context.Context) (reading *Reading, silent bool) {
	// The link is read before anything is decided, so that a keyring that keeps
	// the bridge waiting cancels the action.
	l.gate.fresh()
	l.gate.CheckLink(0)
	l.caller.begin()
	// Its error says no more than the reading does.
	_, _ = l.engine.Tick(ctx)
	now := l.clock.Now()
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
func (l *Local) waiting() string {
	state := l.engine.Snapshot()
	if state.Away {
		return "waiting for you: the modules changed, this looks like another ship; press continue on the site to produce here"
	}
	var spent []string
	for id, name := range state.Exhausted {
		if !state.Rearmed[id] {
			spent = append(spent, name)
		}
	}
	if len(spent) > 0 {
		slices.Sort(spent)
		return "producing, but these wait for you to press continue on the site, their budget is used up: " + strings.Join(spent, ", ")
	}
	return "producing"
}

// Next is when the engine is to work again.
func (l *Local) Next() time.Time { return l.next }

// Hurry has the engine work at once: the pilot changed something.
func (l *Local) Hurry() { l.next = time.Time{} }

// Reads tells whether the engine reads the industry by itself.
func (l *Local) Reads() bool { return l.gate.Reads() }

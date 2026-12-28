package bridge

import (
	"context"
	"time"

	"github.com/dda777/lagrange-bridge/internal/remote"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

// This file is where the main loop meets production. Every game call is made by
// the goroutine of Run: its own readings, the ticks of the engine and the calls
// of the site's server take turns there.
//
// Load on the game with the engine in the bridge, a minute: 9 to 12 list_industry
// by the engine, which the snapshots use too, one list_cargo and one
// get_ship_state for the snapshot, more after a job has changed, and what the
// work takes: actions at least a second apart, each after a `control status`, a
// list_recipes per recipe whose input changed, one more list_industry for a few of
// them, and a list_cargo per plan. TestLocalEngineCallBudget measures it if a call takes
// no time, from 11 calls a minute with two long jobs to 57 with twelve modules and short
// ones; the README has the table. With the times of the live game it is about 33.
//
// The engine returns after each action, so the calls of the site, the pilot's clicks and
// the snapshots have their turn between any two.

// engineReadingFor is how long the engine's reading stands for the bridge's own.
const engineReadingFor = 20 * time.Second

// prepare connects production to the status, the journal and the log.
func (l *Loop) prepare() {
	if l.Produce != nil {
		l.Produce.Feed.Note = func(text string) { l.note("production", text, "") }
		l.Produce.Caller.Before = l.keepStatusFresh
		l.Produce.Caller.Recipes = l.accepts.hear
		l.Produce.Gate.Stale = l.stale
	}
	if l.Calls != nil {
		l.Calls.Note = func(text string) { l.note("calls", text, "") }
	}
}

// gameReady tells whether the last look at the game leaves it open to calls.
func (l *Loop) gameReady() bool {
	return l.game == gameOpen && !l.unreadable && l.backoff == 0 && !l.now().Before(l.gameAfter)
}

// nextWork is when the engine is due. ok is false while there is none or it has
// to wait: for the bridge to find the game open again, or for the site's answer
// to a snapshot it asked for.
func (l *Loop) nextWork() (at time.Time, ok bool) {
	if l.Produce == nil || l.Produce.Engine == nil || l.Produce.Gate.Held() || l.Produce.Engine.Reads() && !l.gameReady() {
		return time.Time{}, false
	}
	return l.Produce.Engine.Next(), true
}

// work lets the engine work if it is due and takes over what it has read.
func (l *Loop) work(ctx context.Context) {
	if at, ok := l.nextWork(); !ok || l.now().Before(at) || ctx.Err() != nil {
		return
	}
	reading, silent := l.Produce.Engine.Tick(ctx)
	if ctx.Err() != nil {
		return
	}
	if reading != nil {
		result := l.classify(ctx, "list_industry", reading.Reply, reading.Err)
		_, _, ok := l.takeIndustry(ctx, reading.Reply, result, reading.At)
		if ok {
			l.engineRead = reading.At
		} else {
			// The site is to know. Events wait for the next snapshot: each one in
			// between would cost the game two more readings.
			l.hurry()
		}
	}
	if silent && l.gameReady() {
		l.setGame("cannot read the game: it did not answer the engine")
		l.backOff()
	}
	l.Produce.Report()
}

// engineReads tells whether the engine has just read the industry, so that the
// bridge need not. The engine reads first and acts then, so a reading from before the last
// action does not do: the cargo is read after it, and the two together would show the input
// gone and no job for it.
func (l *Loop) engineReads() bool {
	return l.Produce != nil && l.Produce.Engine != nil && l.Produce.Engine.Reads() && l.gameReady() &&
		l.engineRead.After(l.Produce.Caller.Acted()) && wallclock.Since(l.now(), l.engineRead) <= engineReadingFor
}

// heard takes what the site says about production.
func (l *Loop) heard(p *site.Production) {
	if l.Produce != nil && l.Produce.Gate.Heard(p) && l.Produce.Engine != nil {
		l.Produce.Engine.Hurry()
	}
}

// tell reports the stops of production and sends the decisions.
func (l *Loop) tell(ctx context.Context) {
	if l.Produce == nil {
		return
	}
	l.Produce.Report()
	if l.status.Site == "ok" && ctx.Err() == nil {
		l.Produce.Feed.Flush(ctx)
	}
}

// calls gives the calls of the site that wait, or a channel that never does.
func (l *Loop) calls() <-chan remote.Call {
	if l.Calls == nil {
		return nil
	}
	return l.Calls.Pending()
}

// serve executes the calls of the site that wait.
func (l *Loop) serve(ctx context.Context) {
	for {
		select {
		case call := <-l.calls():
			l.execute(ctx, call)
		default:
			return
		}
	}
}

func (l *Loop) execute(ctx context.Context, call remote.Call) {
	l.keepStatusFresh()
	stalled := l.Calls.Execute(ctx, call)
	if call.Acts() {
		// The site is to see what came of it, or the bridge that it may act.
		l.hurry()
	}
	if call.Acts() && call.PicksUp() {
		l.cargoRead, l.around.read = time.Time{}, time.Time{}
		// The harpoon takes up to 3 s to reel an object in.
		l.nextTick = l.now().Add(settleFor)
		l.settled = l.nextTick
	}
	if stalled {
		l.stalled = l.now()
		l.nextTick = l.now().Add(settleFor)
		l.settled = l.nextTick
	}
	if l.Produce != nil {
		l.Produce.Report()
	}
}

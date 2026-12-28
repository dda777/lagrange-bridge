// Package bridge is the main loop: it reads the game, derives events, sends
// snapshots to the site and listens to the site's event stream. By itself it only
// reads the game; what may act is in produce.go.
package bridge

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync/atomic"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/journal"
	"github.com/dda777/lagrange-bridge/internal/observe"
	"github.com/dda777/lagrange-bridge/internal/produce"
	"github.com/dda777/lagrange-bridge/internal/remote"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

const (
	minPoll      = 15 * time.Second
	maxPoll      = 120 * time.Second
	closedEvery  = 15 * time.Second
	cargoEvery   = 60 * time.Second
	pollCargoAge = 15 * time.Second
	postGap      = 5 * time.Second
	rateWait     = time.Minute
	blockedFor   = 30 * time.Second
	pipeFirst    = 30 * time.Second
	pipeMax      = 120 * time.Second
	// The client may freeze over an action of its own accord, and then the action
	// and the reading after it get no answer. It comes back soon: the reading waits
	// settleFor, and the first pause if it fails is pipeAfterAction, provided that
	// the action was not longer than stalledFor ago.
	settleFor       = 5 * time.Second
	pipeAfterAction = 10 * time.Second
	stalledFor      = time.Minute
	wakeAtLeast     = 30 * time.Second
	// fullCargoEvery is how often unchanged cargo is sent whole anyway.
	fullCargoEvery = 10 * time.Minute
	restartFirst   = time.Second
	restartMax     = time.Minute
	// After eventsTries failed starts in a row the events program is left alone
	// for eventsPause.
	eventsTries = 3
	eventsPause = 10 * time.Minute
	// maxEventsMessage is for why the events program did not start.
	maxEventsMessage = 200
	maxClockSkew     = 24 * time.Hour
)

var (
	// ErrRevoked means the site revoked the link; the tokens are removed.
	ErrRevoked = errors.New("the link was revoked on the site, run `lagrange-bridge link` again")
	// ErrReplaced means another bridge connected to the account.
	ErrReplaced = errors.New("another lagrange-bridge connected to this account, so this one stops; keep only one running")
)

// EventSource is the game's own event stream; gp.Exec is one.
type EventSource interface {
	Events(ctx context.Context) (<-chan gp.Event, error)
}

// Site is what the loop needs of site.Client.
type Site interface {
	PostState(ctx context.Context, token string, s site.Snapshot) (site.Reply, error)
	// WireSize is the size of the body PostState would send.
	WireSize(s site.Snapshot) int
	Stream(ctx context.Context, token string, on func(site.ServerEvent)) error
}

// Auth is what the loop needs of auth.Source.
type Auth interface {
	Token(ctx context.Context) (string, error)
	Invalidate(access string)
	Forget(ctx context.Context) error
}

// Journal takes the changes of state; the game calls get there by gp.Exec.OnCall.
type Journal interface {
	Write(journal.Entry) error
}

// Clock and Timer are named here for the callers of this package.
type (
	Clock = wallclock.Clock
	Timer = wallclock.Timer
)

// Loop is one bridge. Set the exported fields and call Run once.
type Loop struct {
	GP gp.Caller
	// Clients counts the running game clients; it needs no client.
	Clients func(context.Context) (int, error)
	// Events may be nil.
	Events EventSource
	Site   Site
	Auth   Auth
	// Journal and Log may be nil; Clock nil means the system clock.
	Journal Journal
	Log     func(format string, args ...any)
	Clock   Clock
	// StateDir gets status.json.
	StateDir string
	Version  string
	// Produce is what may act in the game; nil means the bridge only reads.
	Produce *produce.Unit
	// Calls takes the calls the site's server sends; nil means they are ignored.
	Calls *remote.Calls

	// polls counts the `poll` events of the stream; the stream adds to it.
	polls atomic.Uint64

	// The state below belongs to the goroutine of Run.
	// answered is what polls was when the last post the site took was begun.
	answered uint64
	nextTick time.Time
	// settled is before when no cycle starts, whoever asks: the client needs the
	// time after a pick-up or an action that got no answer.
	settled  time.Time
	poll     time.Duration
	lastPost time.Time
	// lastCycle is when the latest cycle started, whatever came of it.
	lastCycle time.Time
	// postAfter holds posting back after a 429.
	postAfter time.Time
	// gameAfter holds the game calls back after a reading that failed.
	gameAfter time.Time
	// unreadable means the game is running or not, but cannot be read until the
	// pilot does something: it is reported as closed and asked again every
	// blockedFor.
	unreadable bool
	backoff    time.Duration
	game       gameState
	modules    []observe.Module
	// The last reading, sent again while there is no newer one.
	industry   []byte
	industryAt *int64
	cargo      []byte
	// cargoSpaced is cargo with the room in it. It goes out instead once the site
	// has said that it takes that: an older one refuses the whole snapshot.
	cargoSpaced []byte
	takesSpace  bool
	// cargoListed has each container as well, for a site that takes them.
	cargoListed     []byte
	takesContainers bool
	accepts         accepts
	takesOnly       bool // the site takes the ids of --only
	takesActions    bool // the site takes how many actions a tick has
	// refineRefused: an older site does not take Bridge.Refine. That goes out from the
	// first snapshot on: a bridge that names it later would count as an old one first.
	refineRefused bool
	refineTaken   bool // the last answer said that the site takes it
	cargoAt       *int64
	cargoRead     time.Time
	ship          *site.Ship
	// cargoRefused is the size of the cargo in a snapshot the site found too
	// large, or 0.
	cargoRefused int
	// ackedCargo is the hash of the cargo the site last took, at ackedAt; a zero
	// ackedAt means the next post carries the cargo.
	ackedCargo [sha256.Size]byte
	ackedAt    time.Time
	// refusedCargo is the hash of cargo the site answered 400 to, at
	// refusedCargoAt; a zero time means there is none.
	refusedCargo   [sha256.Size]byte
	refusedCargoAt time.Time
	// cargoNotes are the latest notes about the cargo, by kind.
	cargoNotes [cargoNoteKinds]string
	around     around
	queue      []site.Event
	// stalled is when an action last brought no answer, until the pause after it.
	stalled time.Time
	// engineRead is when the engine last read the industry.
	engineRead time.Time

	gameEvents    <-chan gp.Event
	eventsCancel  context.CancelFunc
	eventsStarted time.Time
	eventsRetry   time.Time
	eventsBackoff time.Duration
	// eventsFails counts the failed starts in a row.
	eventsFails int
	// eventsPending is a failed end that waits for the next reading to tell
	// whether the game had just gone.
	eventsPending *gp.End
	eventsLast    *time.Time
	// unknown counts the lines of that stream that were not understood.
	unknown      int
	unknownNoted time.Time

	status        Status
	statusWritten time.Time
	// refusedNoted keeps the log from repeating that events were dropped.
	refusedNoted bool
}

func (l *Loop) clock() Clock {
	if l.Clock == nil {
		return wallclock.System{}
	}
	return l.Clock
}

func (l *Loop) now() time.Time { return l.clock().Now() }

func (l *Loop) logf(format string, args ...any) {
	if l.Log != nil {
		l.Log(format, args...)
	}
}

// Run works until ctx is done, which gives nil, or until it cannot go on:
// ErrRevoked, ErrReplaced or an error of Auth.
func (l *Loop) Run(parent context.Context) (err error) {
	// The end of the link cancels the cycle that is under way.
	ctx, stop := context.WithCancelCause(parent)
	ended := func() error {
		if parent.Err() != nil {
			return nil
		}
		return context.Cause(ctx)
	}
	wake := make(chan struct{}, 1)
	streamDone := make(chan struct{})
	l.prepare()
	if l.Produce != nil {
		l.Produce.Report()
	}
	l.writeStatus(true)
	if l.Calls != nil {
		l.Calls.Start(ctx)
		l.status.Calls = l.Calls.Broken()
		l.writeStatus(true)
	}
	go func() {
		defer close(streamDone)
		l.follow(ctx, wake, stop)
	}()
	defer func() {
		stop(nil)
		l.stopEvents()
		<-streamDone
		if l.Calls != nil {
			l.Calls.Wait()
		}
		l.stopped(err)
	}()

	for first := true; ; {
		l.serve(ctx)
		l.work(ctx)
		if !l.now().Before(l.nextTick) {
			if err := l.tick(ctx); err != nil && ctx.Err() == nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return ended()
		}
		// The result of the first cycle is not held back by the write at start.
		l.writeStatus(first)
		first = false
		next := l.nextTick
		if at, ok := l.nextWork(); ok && at.Before(next) {
			next = at
		}
		timer := l.clock().NewTimer(min(next.Sub(l.now()), wakeAtLeast))
		select {
		case <-ctx.Done():
		case <-wake:
			l.polled()
		case call := <-l.calls():
			l.execute(ctx, call)
		case event, ok := <-l.gameEvents:
			if ok {
				l.gameEvent(event)
			} else {
				l.eventsEnded()
			}
		case <-timer.C():
		}
		timer.Stop()
		if ctx.Err() != nil {
			return ended()
		}
	}
}

// Abort records in status.json why the loop was not run at all.
func (l *Loop) Abort(err error) { l.stopped(err) }

// polled answers the site's request for a fresh snapshot. It reads the cargo and
// the ship again only if they are old enough: the site may ask often.
func (l *Loop) polled() {
	if l.now().Sub(l.cargoRead) >= pollCargoAge {
		l.cargoRead = time.Time{}
	}
	if l.now().Sub(l.around.read) >= pollCargoAge {
		l.around.read = time.Time{}
	}
	l.hurry()
}

// stale tells that the site asked for a snapshot and has not answered one since:
// what it last said about production may be out of date.
func (l *Loop) stale() bool { return l.polls.Load() != l.answered }

// hurry brings the next cycle forward. It does not shorten a pause in the game
// calls, and the gap between two cycles still holds.
func (l *Loop) hurry() { l.nextTick = l.now() }

// tick is one cycle: read the game, send a snapshot and set nextTick. The error
// is one the loop cannot go on after.
func (l *Loop) tick(ctx context.Context) error {
	now := l.now()
	// Both starts are kept apart: of cycles, so that nothing that wakes the loop
	// can repeat game calls, and of posts, for the site's limit.
	free := l.postAfter
	for _, last := range []time.Time{l.lastCycle, l.lastPost} {
		if t := last.Add(postGap); !last.IsZero() && t.After(free) {
			free = t
		}
	}
	if l.settled.After(free) {
		free = l.settled
	}
	if now.Before(free) {
		l.nextTick = free
		return nil
	}
	l.lastCycle = now
	snapshot, wait := l.collect(ctx)
	if ctx.Err() != nil {
		return nil
	}
	err := l.post(ctx, *snapshot)
	if err == nil {
		l.tell(ctx)
	}
	// Zero is the usual interval, which the reply to the post may have changed.
	if wait == 0 {
		wait = max(l.poll, minPoll)
	}
	l.nextTick = l.now().Add(wait)
	return err
}

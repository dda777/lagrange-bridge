package fleet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime/debug"
	"sync"
	"time"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/produce"
	"github.com/dda777/lagrange-bridge/internal/site"
)

const (
	// maxWait is how long an account may rest between two looks at its feed and
	// at what the site has said.
	maxWait = 15 * time.Second
	// tickJitter spreads the ticks of many accounts.
	tickJitter = 500 * time.Millisecond
	failMax    = 2 * time.Minute

	planRetryFirst = 30 * time.Second
	planRetryMax   = 10 * time.Minute
	planSlotWait   = time.Minute

	reloadEvery  = time.Minute
	crashFirst   = time.Minute
	crashMax     = 30 * time.Minute
	crashForgets = 10 * time.Minute
	lastFlush    = 3 * time.Second
)

const (
	brokenText  = "the saved state of this production cannot be read on the server: nothing is started or collected until the site is repaired"
	crashedText = "the engine on the server failed and starts again from its saved state"
)

// testTick, if set by a test, runs before each tick.
var testTick func(id string)

var (
	errPlanLater = errors.New("a plan is not asked for yet")
	errPlan      = errors.New("the api gave no plan")
)

// account runs the production of one pilot in a goroutine of its own. Nothing in
// it is shared with another account but the slots of the Fleet.
type account struct {
	id    string
	fleet *Fleet
	log   *slog.Logger
	wake  chan struct{}

	mu      sync.Mutex
	row     Account // the last one listed
	askedAt time.Time
	news    bool // row was not taken over yet
	listed  bool
	lostAt  time.Time // since when it is not listed
	// startsAt: no job is started before, as the lists have said.
	startsAt time.Time
	ended    bool

	// The rest belongs to the goroutine.
	gate   *produce.Gate
	unit   *produce.Unit
	caller *produce.Caller
	remote *remoteCaller

	changed   bool
	tickAt    time.Time
	failures  int // ticks in a row with a call that did not get to the game
	reloadAt  time.Time
	plannedAt time.Time
	planAt    time.Time // no plan is asked for before
	planFails int
	release   func() // gives back the slot for a plan, or nil
}

// update takes a row of the list the api was asked for at askedAt, or nil if the
// account is not on it. It returns false if the goroutine has ended.
func (a *account) update(row *Account, askedAt time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ended {
		return false
	}
	if row == nil {
		if a.listed {
			a.listed, a.lostAt = false, a.fleet.Clock.Now()
		}
		return true
	}
	// The hold counts from now, not from when the goroutine takes the row over.
	now, taken := a.fleet.Clock.Now(), *row
	if at := now.Add(site.HoldFor(taken.HoldStartsMs)); at.After(now) && at.After(a.startsAt) {
		a.startsAt = at
	}
	taken.HoldStartsMs = 0
	urgent := !a.listed || !reflect.DeepEqual(taken, a.row)
	a.row, a.askedAt, a.news, a.listed = taken, askedAt, true, true
	if urgent {
		select {
		case a.wake <- struct{}{}:
		default:
		}
	}
	return true
}

// sync takes over what the site has said. It runs before every call and before
// the engine asks what it may do, so a change stops an action in the last moment.
func (a *account) sync() {
	a.mu.Lock()
	row, askedAt, news, listed, startsAt := a.row, a.askedAt, a.news, a.listed, a.startsAt
	a.news = false
	a.mu.Unlock()
	a.gate.HoldStartsUntil(startsAt)
	// A list asked for before the last plan came may name an older goal than the
	// plan, and the engine would take the way back for a change of the goal.
	if news && (askedAt.After(a.plannedAt) || row.Goal == a.gate.Control().Goal) {
		a.changed = a.gate.Heard(&row.Production) || a.changed
	}
	if !listed || a.fleet.stopping.Err() != nil {
		a.gate.Halt()
	}
}

// over reports whether the account has been off the list for long enough, and
// then takes no more updates.
func (a *account) over() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ended = a.ended || !a.listed && a.fleet.Clock.Now().Sub(a.lostAt) >= a.fleet.linger()
	return a.ended
}

func (a *account) isListed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.listed
}

// run works until the account is off the list or the fleet stops. A panic ends
// the session of this account only; the next one starts from the saved state.
func (a *account) run(ctx context.Context) {
	a.setUp()
	defer a.finish()
	for crashes := 0; ; crashes++ {
		began := a.fleet.Clock.Now()
		if !a.session(ctx) {
			return
		}
		if a.fleet.Clock.Now().Sub(began) > crashForgets {
			crashes = 0
		}
		until := a.fleet.Clock.Now().Add(backoff(crashFirst, crashMax, crashes))
		for now := a.fleet.Clock.Now(); now.Before(until); now = a.fleet.Clock.Now() {
			if !a.rest(min(maxWait, until.Sub(now))) || a.over() {
				return
			}
		}
	}
}

func (a *account) setUp() {
	clock := a.fleet.Clock
	scope := func() ([]string, error) { return []string{produce.ScopeProduce}, nil }
	a.gate = &produce.Gate{Local: true, Engine: site.ModeServer, Scope: scope, Clock: clock}
	a.gate.CheckLink(0) // The list holds only bridges that may produce.
	a.remote = &remoteCaller{client: a.fleet.Client, account: a.id, clock: clock, stopping: a.fleet.stopping, halted: a.gate.Halt, holdStarts: a.gate.HoldStarts, large: a.takePlanSlot}
	a.caller = &produce.Caller{Game: a.remote, Gate: a.gate, Clock: clock, Before: a.sync}
	a.unit = &produce.Unit{Gate: a.gate, Caller: a.caller, Feed: &produce.Feed{
		Clock: clock,
		Note:  func(text string) { a.log.Info("feed", "text", text) },
		Post: func(ctx context.Context, decisions []site.Decision) (int, error) {
			return a.fleet.Client.decisions(ctx, a.id, decisions)
		},
	}}
}

// session returns true if it has to be started again.
func (a *account) session(ctx context.Context) (crashed bool) {
	defer func() {
		if e := recover(); e != nil {
			crashed, a.unit.Engine = true, nil
			a.log.Error("the engine of the account panicked", "panic", e, "stack", string(debug.Stack()))
			a.unit.Feed.Add(engine.Decision{Kind: engine.Errors, Text: crashedText})
		}
	}()
	a.load()
	a.tickAt = a.fleet.Clock.Now().Add(rand.N(engine.Tick))
	for {
		a.sync()
		if a.over() {
			return false
		}
		listed := a.isListed()
		now := a.fleet.Clock.Now()
		if a.unit.Engine == nil && !now.Before(a.reloadAt) {
			a.load()
		}
		if a.changed {
			a.changed, a.failures, a.tickAt = false, 0, now
		}
		if listed {
			a.unit.Report()
		}
		if listed && a.unit.Engine != nil && !now.Before(a.tickAt) {
			a.tick(ctx)
		}
		if listed {
			a.unit.Feed.Flush(a.fleet.stopping)
		}
		wait := maxWait
		if listed && a.unit.Engine != nil {
			wait = min(wait, a.tickAt.Sub(a.fleet.Clock.Now()))
		}
		if !a.rest(wait) {
			return false
		}
	}
}

// rest waits for d or for news. It returns false if the fleet stops.
func (a *account) rest(d time.Duration) bool {
	if a.fleet.stopping.Err() != nil {
		return false
	}
	if d <= 0 {
		return true
	}
	timer := a.fleet.Clock.NewTimer(d)
	defer timer.Stop()
	select {
	case <-a.fleet.stopping.Done():
		return false
	case <-a.wake:
	case <-timer.C():
	}
	return true
}

func (a *account) tick(ctx context.Context) {
	a.remote.begin()
	defer a.freePlanSlot()
	if testTick != nil {
		testTick(a.id)
	}
	a.unit.Engine.Tick(ctx)
	a.fleet.ticks.Add(1)
	// The time before which the api wants no action comes from the call.
	a.unit.Engine.HoldUntil(a.remote.holdUntil)
	now := a.fleet.Clock.Now()
	a.tickAt = a.unit.Engine.Next().Add(rand.N(tickJitter))
	if !a.remote.failed {
		a.failures = 0
		return
	}
	if at := now.Add(backoff(engine.Tick, failMax, a.failures)); at.After(a.tickAt) {
		a.tickAt = at
	}
	a.failures++
}

// load builds the engine from the saved state. An unreadable one stops this
// account: an empty one in its place would start work again that is under way.
func (a *account) load() {
	file := produce.NewStateFile(a.fleet.stateDir(a.id))
	saved, err := func() (engine.State, error) {
		defer a.fleet.disk.take()()
		return file.Load()
	}()
	if err != nil {
		if a.gate.Broken == "" {
			a.log.Error("the account is stopped", "error", err.Error())
		}
		a.gate.Broken, a.unit.Engine = brokenText, nil
		a.reloadAt = a.fleet.Clock.Now().Add(reloadEvery)
		return
	}
	a.gate.Broken = ""
	save := func(s engine.State) error {
		defer a.fleet.disk.take()()
		err := file.Save(s)
		if err != nil {
			a.log.Error("the state cannot be saved", "error", err.Error())
		}
		return err
	}
	planner := &produce.Planner{Gate: a.gate, Ask: a.askPlan}
	a.unit.Engine = produce.NewServer(a.caller, planner, a.unit.Feed, saved, a.fleet.engineConfig(save), a.sync)
	a.unit.Engine.HoldUntil(a.remote.holdUntil)
}

// takePlanSlot is called before the cargo is read for a plan. The slot is held
// until the plan is there: the cargo is by far the largest thing in memory, and
// the api calculates in its only thread.
func (a *account) takePlanSlot(ctx context.Context) (ok bool) {
	a.freePlanSlot()
	a.release, ok = a.fleet.plans.takeWithin(ctx, planSlotWait)
	return ok
}

func (a *account) freePlanSlot() {
	if a.release != nil {
		a.release()
		a.release = nil
	}
}

// askPlan asks the api, and less often for an account whose plans fail.
func (a *account) askPlan(ctx context.Context, cargo, industry json.RawMessage) (json.RawMessage, error) {
	if a.fleet.Clock.Now().Before(a.planAt) {
		return nil, errPlanLater
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(a.fleet.stopping, cancel)()
	plan, hold, err := a.fleet.Client.plan(ctx, a.id, cargo, industry)
	a.gate.HoldStarts(hold)
	a.plannedAt = a.fleet.Clock.Now()
	switch status := site.StatusOf(err); {
	case err == nil:
		a.planFails, a.planAt = 0, time.Time{}
		return plan, nil
	case status == http.StatusNotFound && site.CodeOf(err) == "no_draft",
		status == http.StatusConflict && site.CodeOf(err) == "not_running":
		return nil, err // The planner knows what they mean.
	}
	a.planAt = a.plannedAt.Add(backoff(planRetryFirst, planRetryMax, a.planFails))
	a.planFails++
	a.log.Warn("no plan", "error", err.Error())
	// Not err: another conflict is no word about whether production runs.
	return nil, errPlan
}

// finish sends what the feed still holds, if the api takes it at once.
func (a *account) finish() {
	a.mu.Lock()
	a.ended = true
	a.mu.Unlock()
	defer func() {
		if e := recover(); e != nil {
			a.log.Error("the last lines of the feed are lost", "panic", e)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), lastFlush)
	defer cancel()
	a.unit.Feed.Hurry()
	a.unit.Feed.Flush(ctx)
}

var plainID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// stateDir is the folder of an account. An id that is not a plain name does not
// become a path.
func (f *Fleet) stateDir(id string) string {
	if !plainID.MatchString(id) {
		sum := sha256.Sum256([]byte(id))
		id = "sha256." + hex.EncodeToString(sum[:])
	}
	return filepath.Join(f.StateDir, "accounts", id)
}

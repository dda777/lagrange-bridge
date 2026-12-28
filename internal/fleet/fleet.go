// Package fleet runs the production of the pilots who chose the engine on the
// site: one engine for each of them, whose calls their bridges execute through
// the call queue of the api.
//
// The accounts are kept apart. Each has its own goroutine, state file and pace;
// what they share are bounded numbers of plans and of writes at a time.
package fleet

import (
	"context"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

const (
	// DefaultMaxAccounts is what the memory limit of the container is meant for.
	DefaultMaxAccounts = 1000

	listEvery    = 5 * time.Second
	listRetryMax = time.Minute
	// refusedEvery is how often the log repeats that the api refuses the list.
	refusedEvery = 5 * time.Minute
	// defaultLinger is how long an account may be off the list, as while its
	// bridge connects again, before its goroutine ends.
	defaultLinger = 30 * time.Second
	defaultGrace  = 20 * time.Second
	// endWithin is the time left after the calls were given up.
	endWithin = 5 * time.Second

	maxPlans  = 16
	maxWrites = 16
	// aliveFor is how old the last round of Run may be. It is more than a round
	// with the longest retry takes.
	aliveFor = 3 * time.Minute
)

// Fleet is used once. The fields are set before Run.
type Fleet struct {
	Client   *Client
	StateDir string
	Clock    wallclock.Clock
	Log      *slog.Logger
	// MaxAccounts, Linger and Grace have defaults. Grace is how long an action
	// that was sent may take once the program is told to stop.
	MaxAccounts   int
	Linger, Grace time.Duration
	// ActionsPerTick and ActionPause are those of engine.Config, for every account.
	ActionsPerTick int
	ActionPause    time.Duration

	stopping context.Context
	plans    slots
	disk     slots
	accounts map[string]*account
	working  sync.WaitGroup
	// done holds the ids whose goroutines have ended.
	done chan string

	ticks                      atomic.Int64
	running, lastRound, listed atomic.Int64
}

// slots bounds how many do something at once.
type slots chan struct{}

func (s slots) take() (release func()) {
	s <- struct{}{}
	return func() { <-s }
}

func (s slots) takeWithin(ctx context.Context, d time.Duration) (release func(), ok bool) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case s <- struct{}{}:
		return func() { <-s }, true
	case <-ctx.Done():
	case <-timer.C:
	}
	return nil, false
}

func (f *Fleet) linger() time.Duration {
	if f.Linger > 0 {
		return f.Linger
	}
	return defaultLinger
}

func (f *Fleet) maxAccounts() int {
	if f.MaxAccounts > 0 {
		return f.MaxAccounts
	}
	return DefaultMaxAccounts
}

// Run works until ctx is done. Then no action begins any more, and those already
// sent have Grace to be answered. One that is given up counts as without an
// outcome in the saved state, as it does if the program is killed.
func (f *Fleet) Run(ctx context.Context) {
	f.stopping = ctx
	f.plans, f.disk = make(slots, maxPlans), make(slots, maxWrites)
	f.accounts, f.done = map[string]*account{}, make(chan string)
	calls, giveUp := context.WithCancel(context.WithoutCancel(ctx))
	defer giveUp()

	failures, full := 0, false
	var refusedAt time.Time // when the log last said so
	for ctx.Err() == nil {
		f.lastRound.Store(f.Clock.Now().UnixMilli())
		asked := f.Clock.Now()
		rows, unread, err := f.Client.Accounts(ctx)
		wait := backoff(listEvery, listEvery, 0)
		switch {
		case ctx.Err() != nil:
		case err != nil:
			if status := site.StatusOf(err); status >= 400 && status < 500 {
				// It does not end by itself, and the health check does not show it.
				if refusedAt.IsZero() || asked.Sub(refusedAt) >= refusedEvery {
					refusedAt = asked
					f.Log.Error("the api refuses the list of accounts, no production runs until that is repaired: API_BRIDGE_ENGINE_SECRET must be the same for the api and the engine", "error", err.Error())
				}
			} else if failures == 0 {
				f.Log.Warn("the list of accounts is not available, the running ones go on by themselves", "error", err.Error())
			}
			wait = backoff(listEvery, listRetryMax, failures)
			failures++
		default:
			if failures > 0 {
				f.Log.Info("the list of accounts is available again")
			}
			failures, refusedAt = 0, time.Time{}
			f.listed.Store(f.Clock.Now().UnixMilli())
			if unread > 0 {
				f.Log.Warn("rows of the list of accounts cannot be read", "rows", unread)
			}
			left := f.apply(calls, rows, asked)
			if left > 0 != full {
				full = left > 0
				f.Log.Warn("the limit of accounts", "limit", f.maxAccounts(), "left out", left)
			}
		}
		f.pause(ctx, wait)
	}

	f.Log.Info("stopping", "accounts", len(f.accounts))
	ended := make(chan struct{})
	go func() {
		f.working.Wait()
		close(ended)
	}()
	go func() {
		for {
			select {
			case <-f.done:
			case <-ended:
				return
			}
		}
	}()
	grace := f.Grace
	if grace <= 0 {
		grace = defaultGrace
	}
	if within(ended, grace) {
		return
	}
	f.Log.Warn("calls are given up, their outcome is not known")
	giveUp()
	if !within(ended, endWithin) {
		f.Log.Error("some accounts did not end in time")
	}
}

func within(done <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// pause waits for d and buries the accounts that end meanwhile.
func (f *Fleet) pause(ctx context.Context, d time.Duration) {
	timer := f.Clock.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C():
			return
		case id := <-f.done:
			delete(f.accounts, id)
			f.running.Store(int64(len(f.accounts)))
		}
	}
}

// apply hands the list to the accounts and starts those that are new. It returns
// how many there was no room for.
func (f *Fleet) apply(calls context.Context, rows []Account, asked time.Time) (left int) {
	on := make(map[string]bool, len(rows))
	for _, row := range rows {
		on[row.ID] = true
		if a := f.accounts[row.ID]; a != nil {
			// One that has just ended is started by the next list, once it is buried:
			// there are never two engines for an account.
			a.update(&row, asked)
			continue
		}
		if len(f.accounts) >= f.maxAccounts() {
			left++
			continue
		}
		a := &account{id: row.ID, fleet: f, log: f.Log.With("account", row.ID), wake: make(chan struct{}, 1)}
		a.update(&row, asked)
		f.accounts[row.ID] = a
		f.working.Add(1)
		go func() {
			defer f.working.Done()
			a.log.Info("the account starts")
			a.run(calls)
			a.log.Info("the account ends")
			f.done <- a.id
		}()
	}
	for id, a := range f.accounts {
		if !on[id] {
			a.update(nil, asked)
		}
	}
	f.running.Store(int64(len(f.accounts)))
	return left
}

// Health is what the program says about itself.
type Health struct {
	OK         bool  `json:"ok"`
	Accounts   int64 `json:"accounts"`
	Ticks      int64 `json:"ticks"`
	Goroutines int   `json:"goroutines"`
	// ListedAt is when the api last gave the list of accounts, in ms; 0 if never.
	ListedAt int64 `json:"listedAt"`
}

// Health is safe to call from any goroutine. An api that is down does not make
// the engine unhealthy: to start it again would not help.
func (f *Fleet) Health() Health {
	return Health{
		OK:       f.Clock.Now().Sub(time.UnixMilli(f.lastRound.Load())) < aliveFor,
		Accounts: f.running.Load(), Ticks: f.ticks.Load(), Goroutines: runtime.NumGoroutine(), ListedAt: f.listed.Load(),
	}
}

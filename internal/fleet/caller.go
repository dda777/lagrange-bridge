package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

// The api's own times (api/src/bridge/calls.ts): how long a call may wait in the
// queue there, how long after it was sent the bridge may still execute it, how
// long after that the api waits for the result, and how long an execution that
// has begun may take.
const (
	queueTTL      = 20 * time.Second
	executeWithin = 30 * time.Second
	resultGrace   = 60 * time.Second
	settleMargin  = 60 * time.Second

	// callTimeout outlasts the slowest answer the api can give.
	callTimeout = queueTTL + executeWithin + resultGrace + 15*time.Second
	// unconfirmedFor is the longest time from the request to the last moment at
	// which its call may still act in the game: the result `pipe` may come at the
	// very end, and its settleAt is settleMargin later.
	unconfirmedFor = queueTTL + executeWithin + resultGrace + settleMargin
	// maxHold bounds the times the api names, if the clocks differ.
	maxHold = 5 * time.Minute

	refusedFirst = 15 * time.Second
	refusedMax   = 5 * time.Minute
)

// remoteCaller is a gp.Caller whose calls a bridge executes for the site.
type remoteCaller struct {
	client  *Client
	account string
	clock   wallclock.Clock
	// stopping ends the readings at once and lets no action begin. An action
	// already sent goes on until the ctx of Call ends.
	stopping context.Context
	// halted is told that production does not run on the site.
	halted func()
	// holdStarts is told for how long the api takes no start_job.
	holdStarts func(time.Duration)
	// large, if set, runs before the one reading whose reply is large, the cargo
	// for a plan, and reports whether there is room for it.
	large func(ctx context.Context) bool

	// holdUntil: no action before.
	holdUntil time.Time
	// failed: a call since the last begin did not get to the game.
	failed bool
	// refusals is how many actions in a row were refused on the way to the game.
	refusals int
}

func (c *remoteCaller) begin() { c.failed = false }

func (c *remoteCaller) hold(at time.Time) {
	if limit := c.clock.Now().Add(maxHold); at.After(limit) {
		at = limit
	}
	if at.After(c.holdUntil) {
		c.holdUntil = at
	}
}

func (c *remoteCaller) Call(ctx context.Context, command string, args map[string]json.RawMessage) (gp.Reply, error) {
	if err := allow.Check(command, args, allow.Produce); err != nil {
		return gp.Reply{}, err
	}
	if c.stopping.Err() != nil {
		return gp.Reply{}, fmt.Errorf("%w: the engine stops", gp.ErrNotStarted)
	}
	class, _ := allow.ClassOf(command)
	action := class == allow.Produce
	if !action {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(c.stopping, cancel)()
	}
	if command == "list_cargo" && c.large != nil && !c.large(ctx) {
		return gp.Reply{}, fmt.Errorf("%w: too many plans at once", gp.ErrNotStarted)
	}
	answer, err := c.client.call(ctx, c.account, command, args)
	o := outcomeOf(answer, err)
	c.failed = c.failed || o.err != nil
	if o.halted {
		c.halted()
	}
	if !action {
		return o.reply, o.err
	}
	now := c.clock.Now()
	switch {
	case o.holdStarts > 0:
		c.holdStarts(o.holdStarts) // The other actions go on.
	case errors.Is(o.err, gp.ErrNotStarted):
		c.hold(o.settle)
		c.hold(now.Add(backoff(refusedFirst, refusedMax, c.refusals)))
		c.refusals++
	case o.err != nil:
		if o.settle.IsZero() {
			// Nobody has said how long the call may go on.
			o.settle = now.Add(queueTTL + executeWithin + settleMargin)
		}
		c.hold(o.settle)
	default:
		c.refusals = 0
	}
	return o.reply, o.err
}

// outcome is what a call has come to, in the terms of the engine.
type outcome struct {
	reply gp.Reply
	// err is nil if the game answered, also with a refusal; ErrNotStarted if the
	// call certainly was not executed; ErrOutcomeUnknown in every other case.
	err error
	// settle is the time of the api before which no action makes sense.
	settle time.Time
	// holdStarts, if set, is for how long the api refuses starts, and only them.
	holdStarts time.Duration
	halted     bool
}

// notSent holds the refusals after which the api has certainly not passed the
// call on. A code that is not here counts as unknown, whatever its status.
var notSent = map[string]int{
	"bad_request":        400,
	"not_allowed":        400,
	"not_running":        403,
	"insufficient_scope": 403,
	"not_found":          404,
	"hold":               409,
	"bridge_offline":     409,
	"revoked":            409,
	"aborted":            409,
	"busy":               429,
}

var plainCode = regexp.MustCompile(`^[a-z_]{1,40}$`)

// outcomeOf must never call something not executed that may have been: the work
// would be done twice. The opposite mistake costs a few minutes.
func outcomeOf(r callReply, err error) outcome {
	var api *apiError
	var lost *lostError
	switch {
	case errors.As(err, &api):
		o := outcome{settle: api.SettleAt, halted: api.Code == "not_running"}
		if status, ok := notSent[api.Code]; ok && status == api.Status {
			o.err = fmt.Errorf("%w: %w", gp.ErrNotStarted, err)
			if api.Code == "hold" && api.HoldStarts > 0 {
				o.holdStarts = api.HoldStarts
				return o
			}
			if api.Until.After(o.settle) {
				o.settle = api.Until
			}
			return o
		}
		o.err = fmt.Errorf("%w: %w", gp.ErrOutcomeUnknown, err)
		return o
	case errors.As(err, &lost) && lost.unsent:
		return outcome{err: fmt.Errorf("%w: %w", gp.ErrNotStarted, err)}
	case err != nil:
		return outcome{err: fmt.Errorf("%w: %w", gp.ErrOutcomeUnknown, err)}
	}
	reply := gp.Reply{Raw: r.Reply}
	switch r.Kind {
	case site.ResultOK:
		return outcome{reply: reply}
	case site.ResultGame:
		switch gp.Kind(reply, nil) {
		case gp.OK, gp.Pipe:
			// The bridge had to cut the reply, but it says that the game refused.
			reply = refusedReply(r.Reason)
		}
		return outcome{reply: reply}
	case site.ResultNotAllowed, site.ResultNotSent:
		return outcome{err: fmt.Errorf("%w: the bridge answered %s", gp.ErrNotStarted, r.Kind)}
	}
	// pipe, expired, and whatever a later version may say.
	return outcome{err: fmt.Errorf("%w: the bridge brought no answer", gp.ErrOutcomeUnknown), settle: millis(r.SettleAt)}
}

func refusedReply(reason string) gp.Reply {
	if !plainCode.MatchString(reason) {
		reason = "refused"
	}
	raw, _ := json.Marshal(map[string]any{"code": "game_error", "data": map[string]any{"code": "game_error", "detail": map[string]string{"reason": reason}}})
	return gp.Reply{Raw: raw}
}

// backoff doubles first with every failure in a row before this one, up to most,
// and takes off up to a third at random, so that many accounts do not come back
// at once.
func backoff(first, most time.Duration, failures int) time.Duration {
	d := min(most, first<<min(failures, 10))
	return d - rand.N(d/3+1)
}

// engineConfig: a call without an outcome may still run for unconfirmedFor.
func (f *Fleet) engineConfig(persist func(engine.State) error) engine.Config {
	return engine.Config{HoldFor: unconfirmedFor, MaxChecksPerTick: engine.DefaultMaxChecksPerTick, ActionsPerTick: f.ActionsPerTick, ActionPause: f.ActionPause, Persist: persist}
}

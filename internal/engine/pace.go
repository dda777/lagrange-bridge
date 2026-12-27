package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/gp"
)

// WriterStatus says whether the game takes actions only from a claimed writer.
type WriterStatus struct {
	Draining bool
	Required bool
}

// Writer is the game's claim of the single writer. The engine holds a claim for
// one action at most.
type Writer interface {
	Status(ctx context.Context) (WriterStatus, error)
	// Claim fails if someone else is the writer. Nothing is held then.
	Claim(ctx context.Context) error
	Release(ctx context.Context) error
}

type outcome int

const (
	executed outcome = iota + 1
	// refused: the game answered with a reason, nothing was executed.
	refused
	// unknown: no answer, an action may have been executed.
	unknown
	// notExecuted: the call did not get as far as the game.
	notExecuted
	// deferred: the action has to wait for the writer claim.
	deferred
)

type result struct {
	reply   gp.Reply
	outcome outcome
	// reason is the game's, or a short code: it holds no error text.
	reason string
}

// call makes one call, never a second one. After a failure other than a refusal
// by the game, nothing more is called in this tick.
func (e *Engine) call(ctx context.Context, command string, args map[string]json.RawMessage) result {
	if ctx.Err() != nil {
		e.halted = true
		return result{outcome: notExecuted, reason: "cancelled"}
	}
	var reply gp.Reply
	err := allow.Check(command, args, true)
	if err == nil {
		reply, err = e.GP.Call(ctx, command, args)
	}
	r := result{reply: reply, reason: gp.Kind(reply, err).String()}
	switch kind := gp.Kind(reply, err); {
	case errors.Is(err, gp.ErrNotStarted):
		r.outcome, r.reason = notExecuted, "not_started"
	case kind == gp.NotSent:
		r.outcome = notExecuted
	case kind == gp.Pipe:
		r.outcome = unknown
		e.calm = min(TCalmMax, max(TCalm, 2*e.calm))
		e.calmUntil = e.Clock.Now().Add(e.calm)
	case kind == gp.OK:
		r.outcome, e.calm = executed, 0
	case kind == gp.Game:
		r.outcome, r.reason, e.calm = refused, gp.Reason(reply), 0
	default:
		r.outcome, e.calm = notExecuted, 0
	}
	e.halted = e.halted || r.outcome == unknown || r.outcome == notExecuted
	e.count(command, r)
	return r
}

// count reports a command that keeps failing. Some refusals are part of the work.
func (e *Engine) count(command string, r result) {
	if r.outcome == executed || r.outcome == refused && (r.reason == "too_many_runs" || r.reason == "nothing_made" || r.reason == "busy") {
		e.failures[command] = 0
		return
	}
	e.failures[command]++
	if n := e.failures[command]; n >= maxErrors {
		e.alert("errors:"+command, Decision{Kind: Errors, Text: fmt.Sprintf("%s failed %d times in a row: %s", command, n, r.reason)})
	}
}

// NotBefore returns the time before which a tick can do no action. A caller
// that wants no delay beyond the pace may schedule its next tick for it.
func (e *Engine) NotBefore() time.Time {
	at := e.calmUntil
	if !e.acted.IsZero() && e.acted.Add(TAct).After(at) {
		at = e.acted.Add(TAct)
	}
	return at
}

func (e *Engine) mayAct() bool {
	return !e.halted && e.actions < max(1, e.Config.MaxActionsPerTick) && !e.Clock.Now().Before(e.NotBefore())
}

// act makes one call that changes the game. The caller has asked mayAct.
func (e *Engine) act(ctx context.Context, command string, args map[string]json.RawMessage) result {
	release, ok := e.claim(ctx)
	if !ok {
		e.halted = true
		return result{outcome: deferred}
	}
	defer release()
	r := e.call(ctx, command, args)
	e.actions++
	e.acted = e.Clock.Now()
	return r
}

func (e *Engine) claim(ctx context.Context) (release func(), ok bool) {
	if e.Writer == nil {
		return func() {}, true
	}
	status, err := e.Writer.Status(ctx)
	if err != nil || status.Draining {
		e.count("control status", result{outcome: notExecuted, reason: "actions are not accepted now"})
		return nil, false
	}
	release = func() {}
	if status.Required {
		// A claim is given back even if ctx is done by then.
		release = func() {
			if e.Writer.Release(context.WithoutCancel(ctx)) != nil {
				e.count("control release", result{outcome: unknown, reason: "no answer"})
			}
		}
		if e.Writer.Claim(ctx) != nil {
			e.count("control claim", result{outcome: refused, reason: "held by another program"})
			return nil, false
		}
		e.failures["control claim"] = 0
	}
	e.failures["control status"] = 0
	return release, true
}

// stack merges the stacks in the cargo. The time is taken before the answer, so
// that a lost answer is not followed by another try.
func (e *Engine) stack(ctx context.Context, now time.Time) {
	if !e.mayAct() || !e.stacked.IsZero() && now.Sub(e.stacked) <= TStack {
		return
	}
	r := e.act(ctx, "stack_all", nil)
	if r.outcome == deferred || r.outcome == notExecuted {
		return
	}
	e.stacked = now
	if r.outcome == refused {
		e.emit(Decision{Kind: StackRefused, Text: "the game refused to stack the cargo: " + r.reason})
	}
}

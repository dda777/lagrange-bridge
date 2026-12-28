package engine

import (
	"bytes"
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
	// Claim returns ErrWriterBusy if another program is the writer. After any
	// other error the claim may be held, and the engine releases it later.
	Claim(ctx context.Context) error
	Release(ctx context.Context) error
}

// ErrWriterBusy means another program is the writer.
var ErrWriterBusy = errors.New("another program is the writer")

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

// notSent is the reason of a call the allow list refused.
var notSent = gp.NotSent.String()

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
	err := allow.Check(command, args, allow.Produce)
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
		e.readCalm = min(TCalmMax, max(TCalm, 2*e.readCalm))
		e.readCalmUntil = e.now().Add(e.readCalm)
	case kind == gp.OK:
		r.outcome, e.readCalm = executed, 0
	case kind == gp.Game:
		r.outcome, r.reason, e.readCalm = refused, gp.Reason(reply), 0
	default:
		r.outcome, e.readCalm = notExecuted, 0
	}
	e.halted = e.halted || r.outcome == unknown || r.outcome == notExecuted && r.reason != notSent
	// The start without the stacks is the one that counts.
	if _, withItems := args["item_ids"]; r.wrongStacks(withItems) {
		return r
	}
	// Lost actions are counted by lost.
	if class, _ := allow.ClassOf(command); class != allow.Produce || r.outcome != unknown {
		e.count(command, r)
	}
	return r
}

// count reports a command that keeps failing. Some refusals are part of the work,
// a full hold among them: it is reported as cargo_full.
func (e *Engine) count(command string, r result) {
	if r.outcome == executed || r.outcome == refused && (r.reason == "too_many_runs" || r.reason == "nothing_made" || r.reason == "busy" || r.reason == unknownModule || command == "collect_output" && cargoFull(r.reply)) {
		e.failures[command] = 0
		return
	}
	e.failures[command]++
	if n := e.failures[command]; n >= maxErrors {
		e.alert("errors:"+command, Decision{Kind: Errors, Text: fmt.Sprintf("%s failed %d times in a row: %s", command, n, r.reason)})
	}
}

// cargoFull tells whether the game refused a collect for lack of room.
func cargoFull(reply gp.Reply) bool { return bytes.Contains(reply.Raw, []byte("DestinationFull")) }

// NotBefore returns the time before which a tick can do no action. A caller
// that wants no delay beyond the pace may tick then as well. It must not tick
// later than after Tick: the other ticks watch the jobs. The stop of a single
// command after too many losses is not counted in.
func (e *Engine) NotBefore() time.Time {
	at := e.calmUntil
	if e.readCalmUntil.After(at) {
		at = e.readCalmUntil
	}
	if e.heldUntil.After(at) {
		at = e.heldUntil
	}
	if next := e.acted.Add(e.pause()); !e.acted.IsZero() && next.After(at) {
		at = next
	}
	return at
}

// HoldUntil puts off every action until at; the readings go on. It is for a
// caller whose calls are executed elsewhere: until then a call without an answer
// may still run there. Nothing ends the hold sooner. It is not part of State.
func (e *Engine) HoldUntil(at time.Time) {
	if at = at.Round(0); at.After(e.heldUntil) {
		e.heldUntil = at
	}
}

func (e *Engine) mayAct() bool {
	return !e.halted && !e.idle && !e.now().Before(e.NotBefore())
}

// act makes one call that changes the game. The caller has asked mayAct. The
// pilot may have paused the engine, excluded the module or changed the goal of a
// start since the tick began. An action without a module, which has the id "",
// is barred by any Control.Only.
// The attempt of a start is remembered, and saved, before the call: the program
// may end before the answer. The clock is read last: the computer may have slept
// since the reading of this tick, and then nothing it showed is certain.
func (e *Engine) act(ctx context.Context, moduleID, command string, args map[string]json.RawMessage, attempt *Attempt) result {
	e.idle, e.quick, e.last = true, false, deferred
	release, ok := e.claim(ctx)
	if !ok {
		return result{outcome: deferred}
	}
	defer release()
	if c := e.readControl(); c.State != StateRunning || c.bars(moduleID) || attempt != nil && c.Goal != e.goal {
		return result{outcome: deferred}
	}
	if attempt != nil {
		before := e.acted
		e.acted = e.now()
		attempt.At, attempt.Lost = e.acted, true
		e.remember(moduleID, *attempt)
		saved := e.save()
		if !saved || e.outdated(true) {
			e.acted = before
			e.forget(moduleID)
			if !saved {
				e.reportUnsaved()
			}
			return result{outcome: deferred}
		}
	} else if e.outdated(false) {
		return result{outcome: deferred}
	}
	r := e.call(ctx, command, args)
	e.acted, e.last = e.now(), r.outcome
	if attempt != nil {
		if r.outcome == notExecuted || r.reason == "busy" {
			// Busy: whatever job is there, this call has not started it.
			e.forget(moduleID)
		} else {
			list := e.unconfirmed[moduleID]
			last := &list[len(list)-1]
			last.At, last.Lost = e.acted, r.outcome != refused
			e.trim(moduleID)
		}
	}
	switch r.outcome {
	case executed, refused:
		e.answered(command)
	case unknown:
		// A call cut short by the caller says nothing about the client.
		if ctx.Err() == nil {
			e.lost(command)
		}
	}
	return r
}

// outdated reports whether so much time has passed since the tick began that its
// reading, or for a start the plan, says nothing any more.
func (e *Engine) outdated(start bool) bool {
	now := e.now()
	return now.Before(e.tickAt) || now.Sub(e.tickAt) > maxGap || start && !e.fresh(now)
}

func (e *Engine) claim(ctx context.Context) (release func(), ok bool) {
	if e.Writer == nil {
		return func() {}, true
	}
	if e.releaseOwed {
		e.release(ctx)
	}
	status, err := e.Writer.Status(ctx)
	if err != nil || status.Draining {
		e.count("control status", result{outcome: notExecuted, reason: "actions are not accepted now"})
		return nil, false
	}
	e.failures["control status"] = 0
	if !status.Required {
		return func() {}, true
	}
	if err := e.Writer.Claim(ctx); err != nil {
		e.releaseOwed = !errors.Is(err, ErrWriterBusy)
		e.count("control claim", result{outcome: refused, reason: "the writer was not claimed"})
		return nil, false
	}
	e.failures["control claim"] = 0
	return func() { e.release(ctx) }, true
}

// release gives a claim back even if ctx is done. If that fails, it is tried
// once more before the next action.
func (e *Engine) release(ctx context.Context) {
	e.releaseOwed = e.Writer.Release(context.WithoutCancel(ctx)) != nil
	if e.releaseOwed {
		e.count("control release", result{outcome: unknown, reason: "no answer"})
		return
	}
	e.failures["control release"] = 0
}

// stack merges the stacks in the cargo. Whatever comes of it, the next try is
// after TStack: it goes before all other actions and would take all their time.
func (e *Engine) stack(ctx context.Context, now time.Time) (acted bool) {
	if e.stackDenied || len(e.allowed.Only) > 0 || !e.mayAct() || e.stopped("stack_all", now) || !e.stacked.IsZero() && now.Sub(e.stacked) <= TStack {
		return false
	}
	r := e.act(ctx, "", "stack_all", nil, nil)
	if r.outcome == deferred {
		return false
	}
	e.stacked = now
	if r.reason == gp.ScopeDenied.String() {
		e.stackDenied = true
		e.emit(Decision{Kind: StackRefused, Text: "the bridge has no permission to stack the cargo, it will not try again"})
	}
	if r.outcome == notExecuted {
		return true
	}
	// Merged stacks have other ids than the plan knows.
	e.asked = time.Time{}
	if r.outcome == refused {
		e.emit(Decision{Kind: StackRefused, Text: "the game refused to stack the cargo: " + r.reason})
	}
	return true
}

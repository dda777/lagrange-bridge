package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestClaimIsReleasedWhenCancelled(t *testing.T) {
	r := newRig(t, step7(5))
	w := &fakeWriter{game: r.game, status: WriterStatus{Required: true}}
	r.Writer = w
	r.once()
	ctx, cancel := context.WithCancel(context.Background())
	r.game.on("start_job", answer{err: context.Canceled, then: cancel})
	_, _ = r.Tick(ctx)
	if fmt.Sprint(w.log) != "[claim@0 release@1]" || w.dead {
		t.Error(w.log, w.dead)
	}
}

func TestClaimWithoutAnAnswerIsReleasedBeforeTheNextAction(t *testing.T) {
	r := newRig(t, step7(5))
	w := &fakeWriter{game: r.game, status: WriterStatus{Required: true}, claimErr: errors.New("timeout")}
	r.Writer = w
	r.tick()
	r.wantCalls("start_job", 0)
	if r.NotBefore().After(r.clock.now) {
		t.Error("a deferred action counts as an action")
	}
	w.claimErr = nil
	r.after(Tick)
	r.wantCalls("start_job", 1)
	if fmt.Sprint(w.log) != "[release@0 claim@0 release@1]" {
		t.Error(w.log)
	}

	r = newRig(t, step7(5))
	w = &fakeWriter{game: r.game, status: WriterStatus{Required: true}, claimErr: fmt.Errorf("x: %w", ErrWriterBusy)}
	r.Writer = w
	r.tick()
	r.after(Tick)
	if len(w.log) != 0 {
		t.Error("released a claim of another program", w.log)
	}
}

func TestReleaseFailuresAreCountedInARow(t *testing.T) {
	r := newRig(t, step7(5000))
	w := &fakeWriter{game: r.game, status: WriterStatus{Required: true}}
	r.Writer = w
	r.tick()
	for i := range 8 {
		w.releaseErr = nil
		if i%2 == 0 {
			w.releaseErr = errDown
		}
		r.game.finish("1")
		r.after(TAct)
	}
	r.wantKind(Errors, 0)
}

func TestBusyWriterDoesNotStopPlanning(t *testing.T) {
	r := newRig(t, step7(5))
	r.stacked = time.Time{}
	r.Writer = &fakeWriter{game: r.game, status: WriterStatus{Required: true}, claimErr: ErrWriterBusy}
	r.tick()
	if r.planner.calls != 1 {
		t.Errorf("%d plans", r.planner.calls)
	}
}

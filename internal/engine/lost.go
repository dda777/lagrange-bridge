package engine

import (
	"fmt"
	"time"
)

const (
	// DefaultMaxLostActions and DefaultLostActionsPause: see Config.
	DefaultMaxLostActions   = 3
	DefaultLostActionsPause = 10 * time.Minute
)

func (e *Engine) maxLostActions() int {
	if e.Config.MaxLostActions > 0 {
		return e.Config.MaxLostActions
	}
	return DefaultMaxLostActions
}

func (e *Engine) lostActionsPause() time.Duration {
	if e.Config.LostActionsPause > 0 {
		return e.Config.LostActionsPause
	}
	return DefaultLostActionsPause
}

// lost makes the pause between actions longer after one without an answer. Only
// actions count here: a client that still answers reads may lose every action.
func (e *Engine) lost() {
	now := e.Clock.Now()
	e.lostInRow++
	e.calm = min(TCalmMax, max(TCalm, 2*e.calm))
	e.calmUntil = now.Add(e.calm)
	if e.lostInRow < e.maxLostActions() {
		return
	}
	// The next one lost after the pause stops the actions again.
	pause := e.lostActionsPause()
	e.calmUntil = now.Add(pause)
	e.alert("lost", Decision{Kind: Errors, Text: fmt.Sprintf("%d actions in a row brought no answer, no more for %d min", e.lostInRow, int(pause.Minutes()))})
}

// answered ends the pause: an action was answered, or the state of the game
// shows that a lost one was done.
func (e *Engine) answered() {
	e.lostInRow, e.calm, e.calmUntil = 0, 0, time.Time{}
}

// resume ends a stop after too many lost actions, at the pilot's step.
func (e *Engine) resume() {
	if e.lostInRow >= e.maxLostActions() {
		e.answered()
	}
}

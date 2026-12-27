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
// Losses are counted for each command: that the game answers one of them does
// not prove that another goes through.
func (e *Engine) lost(command string) {
	now := e.Clock.Now()
	e.calm = min(TCalmMax, max(TCalm, 2*e.calm))
	e.calmUntil = now.Add(e.calm)
	e.lostInRow[command]++
	if e.lostInRow[command] < e.maxLostActions() {
		return
	}
	// The next one lost after the pause stops the command again.
	pause := e.lostActionsPause()
	e.stoppedUntil[command] = now.Add(pause)
	e.alert("lost:"+command, Decision{Kind: Errors, Text: fmt.Sprintf("%s brought no answer %d times in a row, no more of it for %d min", command, e.lostInRow[command], int(pause.Minutes()))})
}

// answered ends the pause: the command was answered, or the state of the game
// shows that a lost call of it was executed.
func (e *Engine) answered(command string) {
	e.calm, e.calmUntil = 0, time.Time{}
	delete(e.lostInRow, command)
	delete(e.stoppedUntil, command)
}

// stopped reports whether the command waits after too many losses.
func (e *Engine) stopped(command string, now time.Time) bool {
	return now.Before(e.stoppedUntil[command])
}

// resume ends the stops, at the pilot's step.
func (e *Engine) resume() {
	for command, n := range e.lostInRow {
		if n >= e.maxLostActions() {
			e.answered(command)
		}
	}
}

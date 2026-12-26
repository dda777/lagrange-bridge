package bridge

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/observe"
)

// startEvents subscribes to the game's events, unless it has or it is too soon
// after the last end.
func (l *Loop) startEvents(ctx context.Context) {
	now := l.now()
	if l.Events == nil || l.gameEvents != nil || now.Before(l.eventsRetry) {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	events, err := l.Events.Events(ctx)
	l.eventsStarted = now
	if err != nil {
		cancel()
		l.eventsEnded()
		return
	}
	l.gameEvents, l.eventsCancel = events, cancel
}

// eventsEnded sets when to subscribe again: after 1, 2, 4 ... 60 s.
func (l *Loop) eventsEnded() {
	if l.eventsCancel != nil {
		l.eventsCancel()
	}
	l.gameEvents, l.eventsCancel = nil, nil
	now := l.now()
	if now.Sub(l.eventsStarted) >= restartMax {
		l.eventsBackoff = 0
	}
	l.eventsBackoff = min(max(restartFirst, 2*l.eventsBackoff), restartMax)
	l.eventsRetry = now.Add(l.eventsBackoff)
}

// stopEvents ends the subscription and waits for its process to be gone.
func (l *Loop) stopEvents() {
	if l.gameEvents == nil {
		return
	}
	l.eventsCancel()
	for range l.gameEvents {
	}
	l.gameEvents, l.eventsCancel = nil, nil
}

// gameEvent queues an event of the game's own stream and has it sent soon.
func (l *Loop) gameEvent(e gp.Event) {
	var data map[string]any
	switch e.Name {
	case "industry_job_ready":
		data = l.jobData(e.Payload)
		l.cargoRead = time.Time{}
	case "server_shutdown":
		data = shutdownData(e.Payload)
	case "":
		l.unknownLine()
		return
	default:
		return
	}
	l.pushEvent(l.now(), e.Name, data)
	l.hurry()
}

// unknownLine counts the lines of the game's stream that could not be read and
// tells of them at most once a minute.
func (l *Loop) unknownLine() {
	l.unknown++
	if now := l.now(); l.unknownNoted.IsZero() || now.Sub(l.unknownNoted) >= time.Minute {
		l.note("game events", "skipped "+strconv.Itoa(l.unknown)+" lines of unknown shape", "")
		l.unknown, l.unknownNoted = 0, now
	}
}

// jobData names the module and recipe of an industry_job_ready payload from the
// last reading of the industry: the payload itself carries only ids.
func (l *Loop) jobData(payload []byte) map[string]any {
	var p struct {
		JobID    observe.ID `json:"job_id"`
		ModuleID observe.ID `json:"module_id"`
		RunsMade *float64   `json:"runs_made"`
	}
	data := map[string]any{}
	if json.Unmarshal(payload, &p) != nil {
		return data
	}
	if p.RunsMade != nil {
		data["runs"] = *p.RunsMade
	}
	// A module_id of 0 means none.
	i := slices.IndexFunc(l.modules, func(m observe.Module) bool { return p.ModuleID != "0" && m.ID == string(p.ModuleID) })
	has := func(m observe.Module) bool { return m.Job != nil && m.Job.ID == string(p.JobID) }
	if i < 0 {
		i = slices.IndexFunc(l.modules, has)
	}
	if i >= 0 {
		m := l.modules[i]
		data["module"] = m.Name
		if has(m) {
			data["recipe"] = m.Job.Recipe
		}
	}
	return data
}

// shutdownData keeps the time of the shutdown (Unix seconds, 0 if cancelled)
// and how long is left.
func shutdownData(payload []byte) map[string]any {
	var p struct {
		At          *float64 `json:"at"`
		SecondsLeft *float64 `json:"seconds_left"`
	}
	data := map[string]any{}
	if json.Unmarshal(payload, &p) != nil {
		return data
	}
	if p.At != nil {
		data["at"] = *p.At
	}
	if p.SecondsLeft != nil {
		data["seconds_left"] = *p.SecondsLeft
	}
	return data
}

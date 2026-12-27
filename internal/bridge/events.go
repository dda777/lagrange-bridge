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
	// A stream that was unavailable stays so until it has proven itself.
	if l.status.Events == nil || l.status.Events.State != eventsUnavailable {
		l.setEvents(eventsStarting, "")
	}
	events, err := l.Events.Events(ctx)
	l.eventsStarted = now
	if err != nil {
		cancel()
		l.eventsFailed(truncate(err.Error(), maxEventsMessage), 0)
		l.eventsEnded()
		return
	}
	l.gameEvents, l.eventsCancel = events, cancel
}

func (l *Loop) setEvents(state, message string) {
	l.status.Events = &EventsStatus{State: state, Last: l.eventsLast, Message: message}
}

// eventsFailed counts the failed starts in a row. A program that lived long
// enough begins the count anew.
func (l *Loop) eventsFailed(message string, lived time.Duration) {
	if lived >= restartMax {
		l.eventsFails = 0
	}
	l.eventsFails++
	l.setEvents(eventsUnavailable, message)
	if l.eventsFails == eventsTries {
		l.note("game events are unavailable", message, "next try in 10 minutes")
	}
}

// eventsOver takes in how the events program ended.
func (l *Loop) eventsOver(end *gp.End) {
	if end.Failed {
		l.eventsFailed(end.Message, end.Lived)
		return
	}
	l.eventsFails = 0
	l.status.Events = nil
}

// eventsEnded sets when to subscribe again: after 1, 2, 4 ... 60 s, or after
// 10 minutes once too many starts in a row have failed.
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
	if l.eventsFails >= eventsTries {
		l.eventsRetry = now.Add(eventsPause)
	}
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
	// Stopping a stream that was flowing is not a failure.
	if l.status.Events != nil && l.status.Events.State == eventsOK {
		l.eventsFails = 0
	}
	if l.eventsFails < eventsTries {
		l.status.Events = nil
	}
}

// gameEvent queues an event of the game's own stream and has it sent soon.
func (l *Loop) gameEvent(e gp.Event) {
	if e.End != nil {
		l.eventsOver(e.End)
		return
	}
	at := l.now()
	// The game's time is taken unless the two clocks are far apart.
	if !e.Time.IsZero() && e.Time.Sub(at).Abs() <= maxClockSkew {
		at = e.Time
	}
	if e.Name != "" {
		l.eventsLast = &at
	}
	l.setEvents(eventsOK, "")
	if e.Started {
		return
	}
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
	l.pushEvent(at, e.Name, data)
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

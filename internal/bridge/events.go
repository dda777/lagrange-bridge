package bridge

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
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
		data = jobData(e.Payload)
		l.cargoRead = time.Time{}
	case "server_shutdown":
		data = numbers(e.Payload, "at", "seconds_left")
	default:
		return
	}
	l.pushEvent(l.now(), e.Name, data)
	l.hurry()
}

func object(raw []byte) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

// jobData takes the module, recipe and runs out of a payload whose exact shape
// is not relied on: what is not found under a likely name is left out.
func jobData(payload []byte) map[string]any {
	top := object(payload)
	job, _ := top["job"].(map[string]any)
	module, _ := top["module"].(map[string]any)
	data := map[string]any{}
	text := func(key string, values ...any) {
		for _, v := range values {
			if s, ok := v.(string); ok && s != "" {
				data[key] = s
				return
			}
		}
	}
	text("module", top["module_name"], top["module"], module["name"])
	text("recipe", top["recipe"], top["recipe_name"], job["recipe"])
	for _, v := range []any{top["runs"], job["runs"]} {
		if n, ok := v.(float64); ok {
			data["runs"] = n
			break
		}
	}
	return data
}

func numbers(payload []byte, keys ...string) map[string]any {
	top := object(payload)
	data := map[string]any{}
	for _, key := range keys {
		if n, ok := top[key].(float64); ok {
			data[key] = n
		}
	}
	return data
}

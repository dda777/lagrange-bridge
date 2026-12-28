package bridge

import (
	"encoding/json"
	"runtime"
	"slices"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

const (
	// maxBody stays below the site's limit of 1 MiB.
	maxBody   = 1_000_000
	maxQueued = 200
	maxSent   = 50
	// maxText is for the strings in event data and of the ship.
	maxText    = 64
	maxVersion = 32
)

// heartbeat is the snapshot without anything read from the game.
func (l *Loop) heartbeat() *site.Snapshot {
	engine := "none"
	if l.Produce != nil {
		engine = l.Produce.Name()
	}
	return &site.Snapshot{
		V:      1,
		At:     l.now().UnixMilli(),
		Bridge: site.Bridge{Version: truncate(l.Version, maxVersion), Platform: runtime.GOOS + "/" + runtime.GOARCH, Engine: engine, Loot: l.lootFlag(), Only: l.only(), Refine: !l.refineRefused, Actions: l.actions()},
		Game:   "closed",
		Events: []site.Event{},
	}
}

// only is what the site hears of --only: nothing until it has said that it takes that.
func (l *Loop) only() []string {
	if !l.takesOnly || l.Produce == nil || !l.Produce.Gate.Local {
		return nil
	}
	return l.Produce.Gate.Only
}

// actions is how many of them the engine in this bridge does in a tick, or 0 if there is
// none or the site has not said that it takes that.
func (l *Loop) actions() int {
	if !l.takesActions || l.Produce == nil || !l.Produce.Gate.Local || l.Produce.Engine == nil {
		return 0
	}
	return l.Produce.Engine.Actions()
}

// shipFrom picks the only four fields of get_ship_state that leave the
// computer. Where the ship is and its ids stay here.
func shipFrom(raw json.RawMessage) (*site.Ship, bool) {
	var reply struct {
		Name     *string `json:"ship_name"`
		TypeName *string `json:"type_name"`
		InSpace  bool    `json:"in_space"`
		Berthed  bool    `json:"berthed"`
	}
	if json.Unmarshal(raw, &reply) != nil {
		return nil, false
	}
	short := func(s *string) *string {
		if s == nil {
			return nil
		}
		cut := truncate(*s, maxText)
		return &cut
	}
	return &site.Ship{Name: short(reply.Name), TypeName: short(reply.TypeName), InSpace: reply.InSpace, Berthed: reply.Berthed}, true
}

// truncate cuts s to at most limit characters.
func truncate(s string, limit int) string {
	n := 0
	for i := range s {
		if n == limit {
			return s[:i]
		}
		n++
	}
	return s
}

// pushEvent queues an event to be sent.
func (l *Loop) pushEvent(at time.Time, kind string, data map[string]any) {
	short := make(map[string]any, len(data))
	for key, value := range data {
		if s, ok := value.(string); ok {
			value = truncate(s, maxText)
		}
		short[key] = value
	}
	l.push(site.Event{At: at.UnixMilli(), Kind: kind, Data: short})
}

// push keeps the newest 200 events.
func (l *Loop) push(e site.Event) {
	l.queue = append(l.queue, e)
	if over := len(l.queue) - maxQueued; over > 0 {
		l.queue = slices.Delete(l.queue, 0, over)
	}
}

// dropCargo leaves the cargo out of s and says so.
func dropCargo(s *site.Snapshot) { s.Cargo, s.CargoAt, s.CargoDropped = nil, nil, true }

// fit puts the oldest queued events into s and leaves out what would make it
// too large.
func (l *Loop) fit(s *site.Snapshot) {
	s.Events = append(s.Events, l.queue[:min(len(l.queue), maxSent)]...)
	if s.Cargo != nil && l.cargoRefused > 0 {
		if len(s.Cargo) >= l.cargoRefused {
			dropCargo(s)
		} else {
			l.cargoRefused = 0
		}
	}
	if s.Cargo != nil && l.tooLarge(s) {
		dropCargo(s)
	}
	if s.Nearby != nil && l.tooLarge(s) {
		s.Nearby = nil
	}
	if s.Industry != nil && l.tooLarge(s) {
		s.Industry, s.IndustryAt = nil, nil
	}
}

// tooLarge tells whether s is over the limit of its JSON or of the body on the
// wire. Compressing does not make a snapshot larger in any way that matters, so
// the wire size is asked for only above that limit.
func (l *Loop) tooLarge(s *site.Snapshot) bool {
	n := size(s)
	return n > maxBody || n > site.MaxWire && l.Site.WireSize(*s) > site.MaxWire
}

func size(s *site.Snapshot) int {
	// The replies were parsed as JSON when read, so this cannot fail.
	body, _ := json.Marshal(s)
	return len(body)
}

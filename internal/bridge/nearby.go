package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/nearby"
	"github.com/dda777/lagrange-bridge/internal/site"
)

// This file is about what lies in space around the ship. It is read only with
// --loot, for a link that may pick things up and a site that takes the list; what
// nearby.Filter returns is the only part of the reply that leaves the computer.

const (
	nearbyEvery = 30 * time.Second
	// nearbyRefusedFor is how long a site that refused a snapshot with the list
	// gets none.
	nearbyRefusedFor = 10 * time.Minute
)

// around is what the loop knows of the objects nearby.
type around struct {
	// taken: the site has said that it knows the list; refusedAt: it answered 400
	// to a snapshot with it.
	taken     bool
	refusedAt time.Time
	read      time.Time // when the game was last asked
	items     []nearby.Item
	at        int64 // when items were read; items is nil if there is no list
	// acked is the hash of the list the site has, if known.
	acked [sha256.Size]byte
	known bool
	// noted is what was last written about a reply that could not be used.
	noted string
	// pause grows while list_nearby gets no answer, and it is not asked before
	// after. It is this reading's own: the others and the engine go on.
	pause time.Duration
	after time.Time
	dock  dock
	place place
}

// dock is what the loop knows of the ship being docked. Its reading has a pause of
// its own, so that it holds up nothing else.
type dock struct {
	// taken: the site has said that it takes this.
	taken bool
	// docked is nil if the last reading did not tell.
	docked *bool
	rest   rest
}

// rest is the pause of a reading that got no answer: 30, 60 and then 120 s.
type rest struct {
	pause time.Duration
	after time.Time
}

func (r *rest) over(now time.Time) bool { return !now.Before(r.after) }

// took takes what came of a reading.
func (r *rest) took(kind gp.ErrKind, now time.Time) {
	if kind != gp.Pipe {
		*r = rest{}
		return
	}
	r.pause = min(max(pipeFirst, 2*r.pause), pipeMax)
	r.after = now.Add(r.pause)
}

// loots tells whether things may be picked up and the site takes the list.
func (l *Loop) loots() bool { return l.around.taken && l.Produce != nil && l.Produce.Gate.Loot }

// readNearby reads what lies nearby if it is time. A refusal of the game is no
// trouble: there is nothing around a ship in a dock. No answer is none for the
// cycle either: the list read last stays, with its time, and this reading alone
// waits 30, 60 and then 120 s.
func (l *Loop) readNearby(ctx context.Context) outcome {
	now := l.now()
	if !l.loots() || !l.Produce.Gate.Looks() {
		l.forgetNearby()
		return readOK
	}
	if now.Before(l.around.after) || !l.around.read.IsZero() && now.Before(l.around.read.Add(nearbyEvery)) {
		return readOK
	}
	l.keepStatusFresh()
	reply, err := l.GP.Call(ctx, "list_nearby", nearby.Args())
	if ctx.Err() != nil {
		return readOK
	}
	switch gp.Kind(reply, err) {
	case gp.OK:
	case gp.Game:
		l.forgetNearby()
		l.around.read = l.now()
		return readOK
	case gp.NoClient, gp.NoCharacter, gp.NotPaired, gp.ScopeDenied, gp.ProtocolMismatch:
		return l.classify(ctx, "list_nearby", reply, err)
	default:
		if l.around.pause == 0 {
			reason := gp.Reason(reply)
			if err != nil {
				reason = err.Error()
			}
			l.note("nearby", "not read", reason)
		}
		l.around.pause = min(max(pipeFirst, 2*l.around.pause), pipeMax)
		l.around.after = l.now().Add(l.around.pause)
		return readOK
	}
	l.around.pause, l.around.after = 0, time.Time{}
	l.around.read = l.now()
	items, err := nearby.Filter(reply.Raw)
	if err != nil {
		l.forgetNearby()
		l.around.read = l.now()
		if l.around.noted != err.Error() {
			l.around.noted = err.Error()
			l.note("nearby", "not sent", err.Error())
		}
		return readOK
	}
	l.around.items, l.around.at = items, l.around.read.UnixMilli()
	l.Produce.Gate.Nearby(items, l.around.read)
	l.readPlace(ctx)
	if nearby.Truncated(reply.Raw) {
		l.around.place.told = nil
	}
	l.readDock(ctx)
	return readOK
}

// readDock reads whether the ship is docked, along with the list. Whatever goes
// wrong only leaves that unknown.
func (l *Loop) readDock(ctx context.Context) {
	d := &l.around.dock
	d.docked = nil
	if !d.taken || !d.rest.over(l.now()) {
		return
	}
	l.keepStatusFresh()
	reply, err := l.GP.Call(ctx, "get_dock_status", nil)
	if ctx.Err() != nil {
		return
	}
	kind := gp.Kind(reply, err)
	if d.rest.took(kind, l.now()); kind == gp.OK {
		d.docked = nearby.Docked(reply.Raw)
	}
}

// forgetNearby drops the list: nothing can be picked up by it any more.
func (l *Loop) forgetNearby() {
	l.around.items, l.around.read = nil, time.Time{}
	l.around.pause, l.around.after = 0, time.Time{}
	l.around.dock.docked = nil
	l.around.place.leave()
	if l.Produce != nil {
		l.Produce.Gate.Nearby(nil, time.Time{})
	}
}

// lootFlag is what the site hears of --loot: nil until it has said that it takes
// that, then whether this run was started with it.
func (l *Loop) lootFlag() *bool {
	if !l.around.taken {
		return nil
	}
	on := l.Produce != nil && l.Produce.Gate.Loot
	return &on
}

// addNearby puts the list into s, or a note that it is the one the site has.
func (l *Loop) addNearby(s *site.Snapshot) {
	if !l.loots() || l.around.items == nil {
		return
	}
	s.Nearby = &site.Nearby{At: l.around.at}
	if l.around.dock.taken {
		s.Nearby.Docked = l.around.dock.docked
	}
	if l.around.place.taken {
		s.Nearby.Place = l.around.place.told
	}
	// Items were made here, so this cannot fail.
	text, _ := json.Marshal(l.around.items)
	if s.Nearby.Same = l.around.known && sha256.Sum256(text) == l.around.acked; !s.Nearby.Same {
		s.Nearby.Items = text
	}
}

// nearbyPosted takes what the site answered to s; reply is nil if it did not take it.
func (l *Loop) nearbyPosted(s site.Snapshot, reply *site.Reply) {
	switch {
	case reply == nil:
		l.around.known = l.around.known && s.Nearby != nil && s.Nearby.Same
		return
	case s.Nearby == nil || reply.NeedNearby:
		l.around.known = false
	case !s.Nearby.Same:
		l.around.acked, l.around.known = sha256.Sum256(s.Nearby.Items), true
	}
	l.around.dock.taken, l.around.place.taken = reply.Docked, reply.Place
	l.around.taken = reply.Nearby && (l.around.refusedAt.IsZero() || l.now().Sub(l.around.refusedAt) >= nearbyRefusedFor)
}

// nearbyRefused goes on without the list after a snapshot the site found wrong or
// too large, and tells whether the list may have been the reason.
func (l *Loop) nearbyRefused(s site.Snapshot, why error) bool {
	if s.Nearby == nil && s.Bridge.Loot == nil {
		return false
	}
	if s.Nearby != nil && (s.Nearby.Docked != nil || s.Nearby.Place != nil) && status(why) == http.StatusBadRequest {
		// An older site refuses these fields alone. If it was something else, the next
		// snapshot tells.
		l.around.dock.taken, l.around.place.taken = false, false
		return true
	}
	l.around.taken, l.around.known, l.around.refusedAt = false, false, l.now()
	l.note("site", "refused a snapshot with what lies nearby, sending without it for a while", why.Error())
	return true
}

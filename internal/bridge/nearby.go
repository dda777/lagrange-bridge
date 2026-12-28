package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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
}

// loots tells whether the site is to hear of --loot at all.
func (l *Loop) loots() bool { return l.around.taken && l.Produce != nil && l.Produce.Gate.Loot }

// readNearby reads what lies nearby if it is time. A refusal of the game is no
// trouble: there is nothing around a ship in a dock.
func (l *Loop) readNearby(ctx context.Context) outcome {
	now := l.now()
	if !l.loots() || !l.Produce.Gate.Looks() {
		l.forgetNearby()
		return readOK
	}
	if !l.around.read.IsZero() && now.Before(l.around.read.Add(nearbyEvery)) {
		return readOK
	}
	l.keepStatusFresh()
	reply, err := l.GP.Call(ctx, "list_nearby", nearby.Args())
	if kind := gp.Kind(reply, err); ctx.Err() == nil && kind == gp.Game {
		l.forgetNearby()
		l.around.read = l.now()
		return readOK
	}
	if result := l.classify(ctx, "list_nearby", reply, err); result != readOK {
		return result
	}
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
	return readOK
}

// forgetNearby drops the list: nothing can be picked up by it any more.
func (l *Loop) forgetNearby() {
	l.around.items, l.around.read = nil, time.Time{}
	if l.Produce != nil {
		l.Produce.Gate.Nearby(nil, time.Time{})
	}
}

// addNearby puts the list into s, or a note that it is the one the site has.
func (l *Loop) addNearby(s *site.Snapshot) {
	if !l.loots() || l.around.items == nil {
		return
	}
	s.Nearby = &site.Nearby{At: l.around.at}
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
	l.around.taken = reply.Nearby && (l.around.refusedAt.IsZero() || l.now().Sub(l.around.refusedAt) >= nearbyRefusedFor)
}

// nearbyRefused goes on without the list after a snapshot the site found wrong or
// too large, and tells whether the list may have been the reason.
func (l *Loop) nearbyRefused(s site.Snapshot, why error) bool {
	if s.Nearby == nil && !s.Bridge.Loot {
		return false
	}
	l.around.taken, l.around.known, l.around.refusedAt = false, false, l.now()
	l.note("site", "refused a snapshot with what lies nearby, sending without it for a while", why.Error())
	return true
}

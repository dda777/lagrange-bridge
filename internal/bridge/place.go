package bridge

import (
	"context"
	"encoding/json"
	"math"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/nearby"
)

// This file tells whether two lists of what lies nearby were read at the same place.
// Something picked up and something flown away from both are gone from the next
// list, and only the first may be called picked up. The position itself stays here:
// the site gets a number that changes when the ship has moved on.

// placeStep is how far the ship may move, in metres, and still be at the same place. The
// lists of one place are read at most four steps apart: a step from each list to its
// reading of the ship, and a step from there to the first one of the place. What was
// within reach in one of them is thus within the radius of the other.
const placeStep = (nearby.Radius - nearby.Reach) / 5

// spot is where the ship was.
type spot struct {
	system string
	at     [3]float64
}

func (s *spot) near(other *spot) bool {
	if s == nil || other == nil || s.system != other.system {
		return false
	}
	return math.Hypot(math.Hypot(s.at[0]-other.at[0], s.at[1]-other.at[1]), s.at[2]-other.at[2]) <= placeStep
}

// spotFrom reads get_ship_state, nil if the ship is not in space or it does not say where.
func spotFrom(raw json.RawMessage) *spot {
	var reply struct {
		InSpace  bool            `json:"in_space"`
		System   json.RawMessage `json:"solar_system_id"`
		Position []float64       `json:"position"`
	}
	if json.Unmarshal(raw, &reply) != nil || !reply.InSpace || len(reply.Position) != 3 || len(reply.System) == 0 || string(reply.System) == "null" {
		return nil
	}
	return &spot{system: string(reply.System), at: [3]float64(reply.Position)}
}

// place is what the loop knows of where the lists were read.
type place struct {
	// taken: the site has said that it takes the number.
	taken bool
	last  *spot // the last reading of the ship
	first *spot // the first one of the place with the number n
	n     int64
	// told is the number for the list read last, nil if the ship was on its way or its
	// position is not known.
	told *int64
	rest rest
}

// readPlace reads where the ship is, right after a list. The reading before it was made
// before that list: only if both agree is the place of the list known.
func (l *Loop) readPlace(ctx context.Context) {
	p := &l.around.place
	p.told = nil
	if !p.taken || !p.rest.over(l.now()) {
		return
	}
	l.keepStatusFresh()
	reply, err := l.GP.Call(ctx, "get_ship_state", nil)
	if ctx.Err() != nil {
		return
	}
	kind := gp.Kind(reply, err)
	if p.rest.took(kind, l.now()); kind != gp.OK {
		p.last = nil
		return
	}
	before, now := p.last, spotFrom(reply.Raw)
	p.last = now
	if !now.near(before) {
		return
	}
	if !now.near(p.first) {
		p.first = now
		// It goes on from the time, so that a restarted bridge repeats no number.
		p.n = max(p.n+1, l.now().Unix())
	}
	n := p.n
	p.told = &n
}

// leave forgets the place: the next list is of a new one.
func (p *place) leave() { p.last, p.first, p.told, p.rest = nil, nil, nil, rest{} }

package produce

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/nearby"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

const (
	// ScopeLoot is what the link needs to pick things up.
	ScopeLoot = "bridge:loot"
	// nearbyFor is how long a reading of what lies nearby can be acted on.
	nearbyFor = 90 * time.Second
)

// Nearby takes the objects of the bridge's own reading made at; nil if there is
// none any more.
func (g *Gate) Nearby(items []nearby.Item, at time.Time) { g.near, g.nearAt = items, at }

// Looks tells whether the bridge is to read what lies nearby.
func (g *Gate) Looks() bool { return g.Loot && g.lootLinked }

func lootOff(why string) error { return fmt.Errorf("%w: %s", allow.ErrLootOff, why) }

// mayLoot checks everything about picking up right before a call. It is for
// clicks of the pilot only. Production has no say in it: neither --produce nor the
// scope for it lets anything be picked up, though the game would permit it to a
// pairing made with --produce.
func (g *Gate) mayLoot(ctx context.Context, command, ball string) error {
	g.CheckLink(0)
	switch {
	case !gp.ByPilot(ctx) || command == "list_nearby" || command == "get_dock_status":
		return fmt.Errorf("%w: %q asked for by the site", allow.ErrNotAllowed, command)
	case !g.Loot:
		return lootOff("start with `lagrange-bridge run --loot`")
	case !g.lootLinked:
		return lootOff(g.lootLinkWhy())
	case g.blocked:
		return lootOff(blockedText)
	case g.stalled:
		return lootOff("the stored link took too long to read")
	case wallclock.Since(g.Clock.Now(), g.nearAt) > nearbyFor:
		return lootOff("there is no fresh reading of what lies nearby")
	}
	i := slices.IndexFunc(g.near, func(it nearby.Item) bool { return it.ID == ball })
	switch {
	case i < 0:
		return lootOff("the object is not in the latest reading")
	case (nearby.Command(g.near[i].Kind) == "take") != (command == "take"):
		return lootOff("the object is not picked up that way")
	case g.near[i].Distance > nearby.Reach:
		return lootOff("the object is out of reach")
	}
	return nil
}

func (g *Gate) lootLinkWhy() string {
	return "the link to the site does not permit picking up, run `lagrange-bridge link" + g.flags(false, true) + " --force`"
}

// flags are the ones to pair or link with so that nothing this run has on is lost.
func (g *Gate) flags(produce, loot bool) string {
	var s string
	if g.Local || produce {
		s += " --produce"
	}
	if g.Loot || loot {
		s += " --loot"
	}
	return s
}

// PairCommand is how to pair again with all that this run is to do.
func (g *Gate) PairCommand() string { return "lagrange-bridge pair" + g.flags(false, false) }

// pickup says for the status whether things can be picked up.
func (g *Gate) pickup() string {
	switch {
	case !g.Loot:
		return "off (`lagrange-bridge run --loot`)"
	case !g.lootLinked:
		return "off: " + g.lootLinkWhy()
	case g.blocked:
		return "off: " + blockedText
	case g.lootDenied:
		return "refused by the game, run `" + g.PairCommand() + "` and click Allow in the game"
	}
	return "on, by your click on the site only"
}

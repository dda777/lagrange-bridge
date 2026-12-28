package produce

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/nearby"
)

const (
	chunk, farChunk = "9223372036827610871", "9223372036827610872"
	wreck, farWreck = "31", "32"
)

type answering struct{ calls []string }

func (a *answering) Call(_ context.Context, command string, args map[string]json.RawMessage) (gp.Reply, error) {
	text, _ := json.Marshal(args)
	a.calls = append(a.calls, command+string(text))
	return gp.Reply{Raw: json.RawMessage(`{"code":"scope_denied"}`)}, nil
}

// looting is a gate with everything on and a fresh reading.
func looting() *rig {
	r := newRig(running())
	r.gate.Loot, r.scope = true, []string{"bridge:read", "bridge:produce", "bridge:loot"}
	r.gate.CheckLink(0)
	r.gate.Nearby([]nearby.Item{
		{ID: chunk, Kind: nearby.Ore, Distance: 2500}, {ID: farChunk, Kind: nearby.Ore, Distance: 2510},
		{ID: wreck, Kind: nearby.Wreck, Distance: 0}, {ID: farWreck, Kind: nearby.Container, Distance: 9000},
	}, r.clock.Now())
	return r
}

func ball(id string) map[string]json.RawMessage {
	return map[string]json.RawMessage{"ball_id": json.RawMessage(`"` + id + `"`)}
}

// Both places that ask the gate must give the same answer.
func (r *rig) try(t *testing.T, source, command string, args map[string]json.RawMessage) bool {
	t.Helper()
	ctx := gp.WithSource(context.Background(), source)
	game := &answering{}
	caller := &Caller{Game: game, Gate: r.gate, Clock: r.clock}
	serve := r.gate.Serve(ctx, command, args)
	_, err := caller.Call(ctx, command, args)
	if (serve == nil) != (err == nil) || (err == nil) != (len(game.calls) == 1) {
		t.Errorf("%s: %v, then %v, %q", command, serve, err, game.calls)
	}
	if err != nil && gp.Kind(gp.Reply{}, err) != gp.NotSent {
		t.Errorf("%s: %v is not a refusal", command, err)
	}
	return err == nil
}

func TestPickUpNeedsItsOwnSwitchAndLink(t *testing.T) {
	module := map[string]json.RawMessage{"module_id": json.RawMessage(`7`)}
	for name, c := range map[string]struct {
		change        func(r *rig)
		loot, collect bool
	}{
		"both":    {func(*rig) {}, true, true},
		"neither": {func(r *rig) { r.gate.Loot, r.gate.Local = false, false }, false, false},
		// The pairing of --produce holds the game's scope for cargo, so the game
		// itself would let it take: only this program does not.
		"--produce only":           {func(r *rig) { r.gate.Loot, r.gate.proven = false, true }, false, true},
		"--loot only":              {func(r *rig) { r.gate.Local = false }, true, false},
		"link for production only": {func(r *rig) { r.scope = r.scope[:2] }, false, true},
		"link for pick-up only":    {func(r *rig) { r.scope = []string{"bridge:read", "bridge:loot"} }, true, false},
		"link not readable":        {func(r *rig) { r.fail = errors.New("x") }, false, false},
		"engine on the site":       {func(r *rig) { r.gate.Engine = "server" }, true, true},
		"production idle":          {func(r *rig) { r.gate.site.State = "idle" }, true, true},
		"production paused":        {func(r *rig) { r.gate.site.State = "paused" }, true, true},
		"site says nothing of it":  {func(r *rig) { r.gate.site = nil }, true, true},
		"engine.json damaged":      {func(r *rig) { r.gate.Broken = "x" }, true, false},
		"only some modules":        {func(r *rig) { r.gate.Only = []string{"7"} }, true, true},
	} {
		r := looting()
		c.change(r)
		for command, id := range map[string]string{"take": chunk, "loot": wreck, "list_container": wreck} {
			if r.try(t, gp.SourcePilot, command, ball(id)) != c.loot {
				t.Errorf("%s: %s is not as it should be", name, command)
			}
			if r.try(t, "server", command, ball(id)) {
				t.Errorf("%s: %s without a click", name, command)
			}
		}
		if (r.gate.mayPilot("collect_output", "7") == nil) != c.collect {
			t.Errorf("%s: collect_output: %v", name, r.gate.mayPilot("collect_output", "7"))
		}
		for _, source := range []string{gp.SourcePilot, "server"} {
			if r.try(t, source, "list_nearby", nearby.Args()) {
				t.Errorf("%s: the site may read what is nearby", name)
			}
		}
		if !c.collect && r.gate.may("start_job", "7") == nil {
			t.Errorf("%s: a start", name)
		}
	}
	// Pick-up does not open the way for a call of the site's engine.
	r := looting()
	r.gate.Local, r.gate.Engine, r.gate.site.Mode = false, "server", "server"
	if r.try(t, "server", "collect_output", module) || r.gate.Serve(context.Background(), "list_cargo", nil) == nil {
		t.Error("--loot lets the engine on the site call the game")
	}
}

func TestOnlyWhatTheBridgeHasSeenInReach(t *testing.T) {
	for name, c := range map[string]struct {
		command, id string
		change      func(r *rig)
		ok          bool
	}{
		"ore":                 {"take", chunk, nil, true},
		"ore out of reach":    {"take", farChunk, nil, false},
		"ore looted":          {"loot", chunk, nil, false},
		"content of ore":      {"list_container", chunk, nil, false},
		"wreck":               {"loot", wreck, nil, true},
		"wreck taken":         {"take", wreck, nil, false},
		"wreck out of reach":  {"loot", farWreck, nil, false},
		"content far away":    {"list_container", farWreck, nil, false},
		"never seen":          {"take", "5", nil, false},
		"no id":               {"take", "", nil, false},
		"gone since":          {"take", chunk, func(r *rig) { r.gate.Nearby(nil, r.clock.Now()) }, false},
		"no reading":          {"take", chunk, func(r *rig) { r.gate.Nearby(nil, time.Time{}) }, false},
		"an old reading":      {"take", chunk, func(r *rig) { r.clock.Advance(nearbyFor + time.Second) }, false},
		"not so old a one":    {"take", chunk, func(r *rig) { r.clock.Advance(nearbyFor) }, true},
		"a module for a ball": {"collect_output", chunk, nil, false},
	} {
		r := looting()
		if c.change != nil {
			c.change(r)
		}
		if r.try(t, gp.SourcePilot, c.command, ball(c.id)) != c.ok {
			t.Errorf("%s: %v", name, !c.ok)
		}
	}
	// A number for an id is the same id.
	if !looting().try(t, gp.SourcePilot, "loot", map[string]json.RawMessage{"ball_id": json.RawMessage(`31`)}) {
		t.Error("the id as a number")
	}
}

// Production does not stop because the game refuses to have something picked up.
func TestARefusedPickUpDoesNotStopProduction(t *testing.T) {
	r := looting()
	r.try(t, gp.SourcePilot, "take", ball(chunk))
	if r.gate.denied || r.gate.may("start_job", "7") != nil {
		t.Error("production stopped")
	}
}

func TestAPickUpWithoutTheScopeIsSaid(t *testing.T) {
	r := looting()
	r.try(t, gp.SourcePilot, "take", ball(chunk))
	if s := r.gate.status(); s.PickUp != "refused by the game, run `lagrange-bridge pair --produce --loot` and click Allow in the game" {
		t.Error(s.PickUp)
	}
	r.gate.Block()
	if r.try(t, gp.SourcePilot, "take", ball(chunk)) || r.gate.status().PickUp != "off: the game cannot be read" {
		t.Error(r.gate.status().PickUp)
	}
}

func TestStatusOfPickUp(t *testing.T) {
	r := looting()
	if s := r.gate.status(); s.PickUp != "on, by your click on the site only" {
		t.Error(s.PickUp)
	}
	r.scope = r.scope[:2]
	r.gate.CheckLink(0)
	if s := r.gate.status(); s.PickUp != "off: the link to the site does not permit picking up, run `lagrange-bridge link --produce --loot --force`" {
		t.Error(s.PickUp)
	}
	var notes []string
	unit := &Unit{Gate: r.gate, Feed: &Feed{Clock: r.clock, Note: func(s string) { notes = append(notes, s) }}}
	unit.Report()
	unit.Report()
	if len(notes) != 1 {
		t.Errorf("%q", notes)
	}
	r.gate.Loot = false
	if s := r.gate.status(); s.PickUp != "off (`lagrange-bridge run --loot`)" {
		t.Error(s.PickUp)
	}
	if got := []string{(&Gate{}).PairCommand(), (&Gate{Local: true}).PairCommand(), (&Gate{Loot: true}).PairCommand()}; !slices.Equal(got, []string{"lagrange-bridge pair", "lagrange-bridge pair --produce", "lagrange-bridge pair --loot"}) {
		t.Errorf("%q", got)
	}
	if !errors.Is(lootOff("x"), allow.ErrLootOff) {
		t.Error("not a refusal of the allow list")
	}
}

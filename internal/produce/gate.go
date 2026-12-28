// Package produce joins the engine to the bridge: what permits it to act, its
// planner on the site, its saved state and the feed of its decisions.
//
// Nothing here starts a goroutine: all of it belongs to the goroutine of the
// bridge's main loop, which is also the only one that calls the game.
package produce

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/nearby"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

const (
	// SiteSilence is how long the site's last word holds.
	SiteSilence = 2 * time.Minute
	// linkFor is how long a look at the link holds between two actions.
	linkFor = 15 * time.Second
	// slowLink is how long the stored link may take to read before what was
	// decided ahead of it is too old to be acted on.
	slowLink = 10 * time.Second
	// ScopeProduce is what the link needs to act.
	ScopeProduce = "bridge:produce"
)

// Gate decides whether the bridge may act in the game. Four things must hold at
// once: the game has not refused the pairing, the link may produce, the pilot
// passed --produce on this computer, and the site says that production runs.
type Gate struct {
	// Local is the switch of this computer, --produce.
	Local bool
	// Loot is the other switch of this computer, --loot. It has nothing to do with
	// production, see mayLoot.
	Loot bool
	// Engine is where this bridge expects the engine: site.ModeServer, whose
	// calls it executes, or site.ModeLocal, its own.
	Engine string
	// Only, if not empty, holds the ids of the only modules to act in.
	Only []string
	// Broken, if set, says why this run must not produce whatever else holds.
	// It goes to the site, so it names no file; Detail, for this computer only, may.
	Broken, Detail string
	// Scope is what the stored link may do.
	Scope func() ([]string, error)
	Clock wallclock.Clock
	// Stale, if set, tells that the site has said something changed and the new
	// state has not arrived yet.
	Stale func() bool

	// stalled: the link took too long to read since the last call of fresh.
	stalled bool
	// stray: none of the ids of Only is a module the game lists.
	stray bool

	// linked and lootLinked: the link may produce, and may pick things up.
	linked, lootLinked bool
	linkedAt           time.Time
	// near is what lies nearby, as the bridge read it at nearAt.
	near   []nearby.Item
	nearAt time.Time
	// denied: the game refused an action for lack of a scope; proven: it has
	// answered one otherwise.
	denied, proven bool
	// blocked: the game cannot be read, so nothing may act. lootDenied: the game
	// refused a pick-up for lack of a scope.
	blocked, lootDenied bool
	site                *site.Production
	heardAt             time.Time
	// halted: the site said in between that production does not run.
	halted bool
	// startsAt: no job is started before. It goes by the monotonic clock, which
	// nobody can set.
	startsAt time.Time
}

// HoldStarts keeps jobs from being started for d from now, whoever asks for them.
// Collects and readings go on.
func (g *Gate) HoldStarts(d time.Duration) {
	if d > 0 {
		g.HoldStartsUntil(g.Clock.Now().Add(d))
	}
}

// HoldStartsUntil is HoldStarts for a time taken from Clock earlier. Nothing ends
// a hold sooner: an earlier end than the known one does not count.
func (g *Gate) HoldStartsUntil(at time.Time) {
	if at.After(g.startsAt) {
		g.startsAt = at
	}
}

// holding is for how long no job is started yet, or 0.
func (g *Gate) holding() time.Duration { return max(0, g.startsAt.Sub(g.Clock.Now())) }

// Heard takes the site's answer to a snapshot; nil if it said nothing about
// production. It reports whether anything changed.
func (g *Gate) Heard(p *site.Production) (changed bool) {
	was, halted := g.site, g.halted
	g.site, g.heardAt, g.halted = p, g.Clock.Now(), false
	if p != nil {
		g.HoldStarts(site.HoldFor(p.HoldStartsMs))
	}
	if p == nil || was == nil {
		return p != was
	}
	// The pilot pressed "continue", or started production anew.
	if p.Resume > was.Resume || p.State == site.StateRunning && was.State != site.StateRunning {
		g.denied = false
	}
	return halted || p.State != was.State || p.Mode != was.Mode || p.Goal != was.Goal || p.Resume != was.Resume || !slices.Equal(p.Excluded, was.Excluded)
}

// CheckLink looks at the stored link: the pilot may have linked again meanwhile.
func (g *Gate) CheckLink(maxAge time.Duration) {
	if now := g.Clock.Now(); g.linkedAt.IsZero() || wallclock.Since(now, g.linkedAt) >= maxAge {
		scope, err := g.Scope()
		g.linked, g.linkedAt = err == nil && slices.Contains(scope, ScopeProduce), now
		g.lootLinked = err == nil && slices.Contains(scope, ScopeLoot)
		// A locked keyring can hold this up for as long as the pilot is away.
		g.stalled = g.stalled || wallclock.Since(g.Clock.Now(), now) > slowLink
	}
}

// fresh starts a new decision: what was slow before it does not count.
func (g *Gate) fresh() { g.stalled = false }

// Held tells that nothing is to be done until the site has been asked again. A
// site that stays silent is another matter: see SiteSilence.
func (g *Gate) Held() bool {
	return g.Stale != nil && g.Stale() && wallclock.Since(g.Clock.Now(), g.heardAt) < SiteSilence
}

// Listed takes the ids of the modules of a reading.
func (g *Gate) Listed(ids []string) {
	g.stray = len(g.Only) > 0 && !slices.ContainsFunc(g.Only, func(id string) bool { return slices.Contains(ids, id) })
}

// hint names the flag to change if this bridge was started for another engine
// than the site is set to.
func (g *Gate) hint() string {
	switch {
	case !g.Local || g.site == nil || g.site.Mode == g.Engine:
		return ""
	case g.site.Mode == site.ModeLocal:
		return "the site is set to run the engine in the bridge: add --engine local to `lagrange-bridge run --produce`"
	case g.site.Mode == site.ModeServer:
		return "the site is set to run the engine itself: remove --engine local from `lagrange-bridge run --produce`"
	}
	return ""
}

// deny remembers that the game refused an action for lack of a scope.
func (g *Gate) deny() { g.denied, g.proven = true, false }

// Block refuses every action until Unblock: the game cannot be read. What it
// answered before says nothing about a new pairing.
func (g *Gate) Block() { g.blocked, g.proven, g.lootDenied = true, false, false }

// Unblock ends Block: the game has been read again.
func (g *Gate) Unblock() { g.blocked = false }

const blockedText = "the game cannot be read"

// Halt holds until the site's next word: it does not let the engine work.
func (g *Gate) Halt() { g.halted = true }

// goalIs takes the goal a plan was made for, which is newer than the last word
// about production; empty if there is none.
func (g *Gate) goalIs(goal string) {
	if g.site != nil {
		p := *g.site
		p.Goal = goal
		g.site = &p
	}
}

// verdict is what the layers allow together.
type verdict struct {
	state string // of engine.Control
	goal  string // empty: nothing may be started
	// why nothing is started, or empty.
	why string
	// stop is the kind of the decision that tells the pilot, or empty if the
	// pilot has chosen it so.
	stop string
	// held: only starts are kept back, and that ends by itself.
	held bool
}

func (g *Gate) verdict() verdict {
	idle := func(why, stop string) verdict { return verdict{state: engine.StateIdle, why: why, stop: stop} }
	switch {
	case !g.Local:
		return idle("off on this computer, start with `lagrange-bridge run --produce`", "")
	case g.Broken != "":
		return idle(g.Broken, engine.Errors)
	case !g.linked:
		return idle("the link to the site does not permit production, run `lagrange-bridge link"+g.flags(true, false)+" --force`", engine.Errors)
	case g.site == nil:
		return idle("the site has not said whether to produce", "")
	case g.site.State != site.StateRunning && g.site.State != site.StatePaused:
		if hint := g.hint(); hint != "" {
			return idle("off on the site; "+hint, "")
		}
		return idle("off on the site", "")
	case g.site.Mode != g.Engine:
		if hint := g.hint(); hint != "" {
			return idle(hint, engine.Errors)
		}
		return idle("the site asks for an engine this bridge does not know", engine.Errors)
	case g.site.State == site.StatePaused, g.halted:
		return verdict{state: engine.StatePaused, why: pausedWhy(g.site)}
	case g.denied:
		return verdict{state: engine.StatePaused, why: "the game did not permit an action: run `" + g.PairCommand() + "`, click Allow in the game, then press continue on the site", stop: engine.Errors}
	case wallclock.Since(g.Clock.Now(), g.heardAt) >= SiteSilence:
		return verdict{state: engine.StateRunning, why: "the site has not answered for 2 minutes, no new jobs until it does", stop: engine.NoPlan}
	case g.site.Goal == "" && g.Engine == site.ModeLocal:
		return verdict{state: engine.StateRunning, why: "there is no goal in the planner on the site, no new jobs", stop: engine.NoPlan}
	}
	if left := g.holding(); left > 0 {
		// Without a goal the engine collects and starts nothing.
		why := fmt.Sprintf("no new jobs for %d s: the engine has just been moved, or the outcome of the last action is not known yet", int(math.Ceil(left.Seconds())))
		return verdict{state: engine.StateRunning, why: why, held: true}
	}
	return verdict{state: engine.StateRunning, goal: g.site.Goal}
}

// pausedWhy tells why the site has paused production.
func pausedWhy(p *site.Production) string {
	if p.State != site.StatePaused || p.PausedBy != "goal" {
		return "paused on the site"
	}
	const next = ", look at it and press continue on the site"
	switch p.PausedSource {
	case "agent":
		return "paused: the plan was changed by an agent" + next
	case "link":
		return "paused: the plan was changed from a link, an import or an old tab" + next
	case "quarantine":
		return "paused: the plan was changed from a sign-in added less than a day ago, check that it was you before you press continue on the site"
	}
	return "paused: the plan was changed" + next
}

// Control is what the engine may do now.
func (g *Gate) Control() engine.Control {
	v := g.verdict()
	// The engine asks again right before an action: a poll that came during its
	// tick stops it there.
	if v.state == engine.StateRunning && g.Held() {
		v.state, v.goal = engine.StatePaused, ""
	}
	c := engine.Control{State: v.state, Goal: v.goal, Excluded: map[string]bool{}, Only: g.Only}
	if g.site != nil {
		c.Resume = g.site.Resume
		for _, id := range g.site.Excluded {
			c.Excluded[id] = true
		}
	}
	return c
}

// Reads tells whether the engine reads the game by itself.
func (g *Gate) Reads() bool { return g.verdict().state != engine.StateIdle }

func off(why string) error { return fmt.Errorf("%w: %s", allow.ErrProduceOff, why) }

// may checks everything once more right before an action. It returns a refusal of
// the allow list, which rules out that anything was executed.
func (g *Gate) may(command, moduleID string) error {
	g.CheckLink(0)
	v := g.verdict()
	switch {
	case g.blocked:
		return off(blockedText)
	case v.state != engine.StateRunning:
		return off(v.why)
	case v.held && command == "start_job":
		return off(v.why)
	case v.why != "" && !v.held && (command != "collect_output" || g.Engine != site.ModeLocal):
		return off(v.why)
	case g.Engine == site.ModeLocal && g.Held():
		return off("the site has a change this bridge has not heard yet")
	case g.stalled:
		return off("the stored link took too long to read")
	// Stacking has no module: it would change the whole cargo.
	case len(g.Only) > 0 && command == "stack_all":
		return off("--only: the cargo is not stacked")
	case moduleID != "" && len(g.Only) > 0 && !slices.Contains(g.Only, moduleID):
		return off("the module is not among those of --only")
	case moduleID != "" && slices.Contains(g.site.Excluded, moduleID):
		return off("the module is excluded on the site")
	}
	return nil
}

// mayPilot is may for a click of the pilot on the site. It needs this computer to
// let the bridge act and the link to permit it. Where the engine runs, whether it
// does and what it was told to leave alone say nothing about what the pilot does
// himself. A click may collect and nothing else; for picking up see mayLoot.
func (g *Gate) mayPilot(command, moduleID string) error {
	g.CheckLink(0)
	switch {
	case command != "collect_output":
		return fmt.Errorf("%w: %q by a click on the site", allow.ErrNotAllowed, command)
	case moduleID == "":
		return fmt.Errorf("%w: no module", allow.ErrBadArgument)
	case !g.Local || g.Broken != "" || !g.linked:
		return off(g.verdict().why)
	case g.blocked:
		return off(blockedText)
	case g.stalled:
		return off("the stored link took too long to read")
	case len(g.Only) > 0 && !slices.Contains(g.Only, moduleID):
		return off("the module is not among those of --only")
	}
	return nil
}

// Serve gives a reason not to execute a call of the site's server. Readings need
// all but the site's state: it reaches the bridge later than the first call.
func (g *Gate) Serve(ctx context.Context, command string, args map[string]json.RawMessage) error {
	g.fresh()
	class, _ := allow.ClassOf(command)
	if class == allow.Look || class == allow.Loot {
		return g.mayLoot(ctx, command, idOf(args, "ball_id"))
	}
	if gp.ByPilot(ctx) {
		return g.mayPilot(command, idOf(args, "module_id"))
	}
	if class == allow.Produce {
		if g.Engine != site.ModeServer {
			return off("this bridge runs the engine itself")
		}
		return g.may(command, "")
	}
	g.CheckLink(linkFor)
	switch {
	case !g.Local || g.Broken != "" || !g.linked:
		return off(g.verdict().why)
	case g.Engine != site.ModeServer:
		return off("this bridge runs the engine itself")
	}
	return nil
}

// Status is what `lagrange-bridge status` shows of all this.
type Status struct {
	// The four layers.
	Pairing string `json:"pairing"`
	Link    string `json:"link"`
	Local   string `json:"local"`
	Site    string `json:"site"`
	// Engine is what is done now, or why nothing is.
	Engine string `json:"engine"`
	// PickUp says whether things in space may be picked up.
	PickUp string   `json:"pickUp,omitempty"`
	Only   []string `json:"only,omitempty"`
	// Waiting holds the stops the site knows of that only the pilot can end.
	Waiting []string  `json:"waiting,omitempty"`
	Last    *Decision `json:"last,omitempty"`
}

// Decision is the latest line of the feed.
type Decision struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

func (g *Gate) status() Status {
	s := Status{
		Pairing: "not known until the first action (`lagrange-bridge pair --produce`)", Link: "no production (`lagrange-bridge link --produce --force`)",
		Local: "off (`lagrange-bridge run --produce`)", Site: "nothing said yet", Only: g.Only, PickUp: g.pickup(),
	}
	switch {
	case g.denied:
		s.Pairing = "refused by the game (`" + g.PairCommand() + "`)"
	case g.proven:
		s.Pairing = "ok"
	}
	if g.linked {
		s.Link = "ok"
	}
	if g.Local {
		s.Local = "on, engine " + g.where()
	}
	if g.site != nil {
		s.Site = fmt.Sprintf("%.20s, mode %.20s", g.site.State, g.site.Mode)
		for _, w := range g.site.Waiting {
			s.Waiting = append(s.Waiting, waitingText(w))
		}
	}
	v := g.verdict()
	switch {
	case v.why == g.Broken && g.Detail != "":
		s.Engine = "not producing: " + g.Detail
	case v.why != "" && v.state == engine.StateRunning:
		s.Engine = "collecting only: " + v.why
	case v.why != "":
		s.Engine = "not producing: " + v.why
	case g.blocked:
		s.Engine = "not producing: " + blockedText
	case g.stray:
		s.Engine = "not producing: " + strayText
	default:
		s.Engine = "producing"
	}
	return s
}

const strayText = "none of the ids of --only is a module the game lists"

func waitingText(w site.Waiting) string {
	switch {
	case w.Reason == engine.ReasonBudget && w.Recipe != "":
		return fmt.Sprintf("waiting for you: budget for %.100s", w.Recipe)
	case w.Reason == engine.ReasonAway:
		return "waiting for you: another ship"
	}
	return "waiting for you"
}

func (g *Gate) where() string {
	if g.Engine == site.ModeLocal {
		return "in this bridge"
	}
	return "on the site"
}

// ParseOnly reads the ids of --only.
func ParseOnly(list string) ([]string, error) {
	if list == "" {
		return nil, nil
	}
	ids := strings.Split(list, ",")
	for i, id := range ids {
		if ids[i] = strings.TrimSpace(id); !moduleID.MatchString(ids[i]) {
			return nil, fmt.Errorf("--only takes module ids separated by commas, not %q", id)
		}
	}
	return ids, nil
}

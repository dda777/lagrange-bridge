// Package produce joins the engine to the bridge: what permits it to act, its
// planner on the site, its saved state and the feed of its decisions.
//
// Nothing here starts a goroutine: all of it belongs to the goroutine of the
// bridge's main loop, which is also the only one that calls the game.
package produce

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

const (
	// SiteSilence is how long the site's last word holds.
	SiteSilence = 2 * time.Minute
	// linkFor is how long a look at the link holds between two actions.
	linkFor = 15 * time.Second
	// ScopeProduce is what the link needs to act.
	ScopeProduce = "bridge:produce"
)

// Gate decides whether the bridge may act in the game. Four things must hold at
// once: the game has not refused the pairing, the link may produce, the pilot
// passed --produce on this computer, and the site says that production runs.
type Gate struct {
	// Local is the switch of this computer, --produce.
	Local bool
	// Engine is where this bridge expects the engine: site.ModeServer, whose
	// calls it executes, or site.ModeLocal, its own.
	Engine string
	// Only, if not empty, holds the ids of the only modules to act in.
	Only []string
	// Broken, if set, says why this run must not produce whatever else holds.
	Broken string
	// Scope is what the stored link may do.
	Scope func() ([]string, error)
	Clock wallclock.Clock

	linked   bool
	linkedAt time.Time
	// denied: the game refused an action for lack of a scope; proven: it has
	// answered one otherwise.
	denied, proven bool
	site           *site.Production
	heardAt        time.Time
	// halted: the site said in between that production does not run.
	halted bool
}

// Heard takes the site's answer to a snapshot; nil if it said nothing about
// production. It reports whether anything changed.
func (g *Gate) Heard(p *site.Production) (changed bool) {
	was, halted := g.site, g.halted
	g.site, g.heardAt, g.halted = p, g.Clock.Now(), false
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
	}
}

// deny remembers that the game refused an action for lack of a scope.
func (g *Gate) deny() { g.denied, g.proven = true, false }

// halt holds until the site's next word: it does not let the engine plan.
func (g *Gate) halt() { g.halted = true }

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
}

func (g *Gate) verdict() verdict {
	idle := func(why, stop string) verdict { return verdict{engine.StateIdle, "", why, stop} }
	switch {
	case !g.Local:
		return idle("off on this computer, start with `lagrange-bridge run --produce`", "")
	case g.Broken != "":
		return idle(g.Broken, engine.Errors)
	case !g.linked:
		return idle("the link to the site does not permit production, run `lagrange-bridge link --produce --force`", engine.Errors)
	case g.site == nil:
		return idle("the site has not said whether to produce", "")
	case g.site.State != site.StateRunning && g.site.State != site.StatePaused:
		return idle("off on the site", "")
	case g.site.Mode != g.Engine:
		return idle(mismatch(g.site.Mode, g.Engine), engine.Errors)
	case g.site.State == site.StatePaused, g.halted:
		return verdict{engine.StatePaused, "", "paused on the site", ""}
	case g.denied:
		return verdict{engine.StatePaused, "", "the game did not permit an action: run `lagrange-bridge pair --produce`, click Allow in the game, then press continue on the site", engine.Errors}
	case wallclock.Since(g.Clock.Now(), g.heardAt) >= SiteSilence:
		return verdict{engine.StateRunning, "", "the site has not answered for 2 minutes, no new jobs until it does", engine.NoPlan}
	case g.site.Goal == "" && g.Engine == site.ModeLocal:
		return verdict{engine.StateRunning, "", "there is no goal in the planner on the site, no new jobs", engine.NoPlan}
	}
	return verdict{engine.StateRunning, g.site.Goal, "", ""}
}

func mismatch(onSite, here string) string {
	if here == site.ModeLocal {
		return fmt.Sprintf("the site is set to run the engine itself (mode %.20q), this bridge was started with --engine local: only one of them may produce", onSite)
	}
	return fmt.Sprintf("the site expects the engine in the bridge (mode %.20q), this bridge was started without --engine local", onSite)
}

// Control is what the engine may do now.
func (g *Gate) Control() engine.Control {
	v := g.verdict()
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
	case v.state != engine.StateRunning:
		return off(v.why)
	case v.why != "" && (command != "collect_output" || g.Engine != site.ModeLocal):
		return off(v.why)
	case moduleID != "" && len(g.Only) > 0 && !slices.Contains(g.Only, moduleID):
		return off("the module is not among those of --only")
	}
	return nil
}

// Serve gives a reason not to execute a call of the site's server. Readings need
// all but the site's state: it reaches the bridge later than the first call.
func (g *Gate) Serve(_ context.Context, command string) error {
	if class, _ := allow.ClassOf(command); class == allow.Produce {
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
	Engine string    `json:"engine"`
	Only   []string  `json:"only,omitempty"`
	Last   *Decision `json:"last,omitempty"`
}

// Decision is the latest line of the feed.
type Decision struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

func (g *Gate) status() Status {
	s := Status{
		Pairing: "not known until the first action (`lagrange-bridge pair --produce`)", Link: "no production (`lagrange-bridge link --produce --force`)",
		Local: "off (`lagrange-bridge run --produce`)", Site: "nothing said yet", Only: g.Only,
	}
	switch {
	case g.denied:
		s.Pairing = "refused by the game (`lagrange-bridge pair --produce`)"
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
	}
	v := g.verdict()
	switch {
	case v.why != "" && v.state == engine.StateRunning:
		s.Engine = "collecting only: " + v.why
	case v.why != "":
		s.Engine = "not producing: " + v.why
	default:
		s.Engine = "producing"
	}
	return s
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

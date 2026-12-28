package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/auth"
	"github.com/dda777/lagrange-bridge/internal/bridge"
	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/journal"
	"github.com/dda777/lagrange-bridge/internal/produce"
	"github.com/dda777/lagrange-bridge/internal/remote"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

// Replaced by tests.
var clock wallclock.Clock = wallclock.System{}

// minPause is the shortest --action-pause: the client freezes for a moment on each action.
const minPause = 200 * time.Millisecond

// runOptions is what the pilot allows this run to do in the game.
type runOptions struct {
	produce bool
	loot    bool
	engine  string
	only    []string
	// actionsPerTick and actionPause: see engine.Config.
	actionsPerTick int
	actionPause    time.Duration
}

func runFlags(args []string, stderr io.Writer) (runOptions, error) {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	produceOn := flags.Bool("produce", false, "allow starting and collecting production jobs in the game")
	lootOn := flags.Bool("loot", false, "read what lies near the ship and pick up what the pilot clicks on the site")
	where := flags.String("engine", site.ModeServer, "where the engine runs: server (on the site) or local (in this bridge)")
	only := flags.String("only", "", "act only in these modules: ids separated by commas")
	perTick := flags.Int("actions-per-tick", 0, "with --engine local: how many jobs to collect and start after one look at the modules; 0 is up to two in each module, 1 is one, 15 s apart")
	pause := flags.Duration("action-pause", engine.DefaultActionPause, "with --engine local: the least time between two of them")
	if err := noArgs(flags, args, stderr); err != nil {
		return runOptions{}, err
	}
	o := runOptions{produce: *produceOn, loot: *lootOn, engine: *where, actionsPerTick: *perTick, actionPause: *pause}
	if o.engine != site.ModeServer && o.engine != site.ModeLocal {
		return o, fmt.Errorf("--engine is server or local, not %q", o.engine)
	}
	var err error
	if o.only, err = produce.ParseOnly(*only); err != nil {
		return o, err
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if (given["actions-per-tick"] || given["action-pause"]) && (!o.produce || o.engine != site.ModeLocal) {
		return o, errors.New("--actions-per-tick and --action-pause need --produce --engine local")
	}
	if o.actionsPerTick < 0 || o.actionsPerTick > engine.MaxActionsPerTick {
		return o, fmt.Errorf("--actions-per-tick is a number from 0 to %d", engine.MaxActionsPerTick)
	}
	if o.actionPause < minPause || o.actionPause > engine.TAct {
		return o, fmt.Errorf("--action-pause is a time from %v to %v", minPause, engine.TAct)
	}
	if !o.produce && (given["engine"] || given["only"]) {
		return o, errors.New("--engine and --only need --produce")
	}
	if given["only"] && len(o.only) == 0 {
		return o, errors.New("--only needs at least one module id")
	}
	return o, nil
}

// setUpProduction gives the loop its way to the game, exec, for its own readings
// and for what may act. Without --produce and --loot nothing may: the gate stays
// shut and calls of the site are refused.
func setUpProduction(loop *bridge.Loop, o runOptions, dir string, exec gp.Exec, client *site.Client, source *auth.Source, j *journal.Journal) error {
	exec.Look = o.loot
	loop.Clock, loop.GP = clock, exec
	exec.Produce, exec.Loot = o.produce, o.loot // Not for the readings, which have their copy.
	gate := &produce.Gate{Local: o.produce, Loot: o.loot, Engine: o.engine, Only: o.only, Scope: source.Scope, Clock: clock}
	caller := &produce.Caller{Game: exec, Gate: gate, Clock: clock}
	feed := &produce.Feed{Clock: clock, Post: func(ctx context.Context, decisions []site.Decision) (int, error) {
		var reply site.DecisionsReply
		err := site.WithToken(ctx, source, func(token string) (err error) {
			reply, err = client.PostDecisions(ctx, token, decisions)
			return err
		})
		return reply.Skipped, err
	}}
	loop.Produce = &produce.Unit{Gate: gate, Feed: feed, Caller: caller}
	loop.Calls = &remote.Calls{
		Game: caller, Produce: o.produce, Loot: o.loot, Allowed: gate.Serve, Store: remote.NewFileStore(dir), Clock: clock, Record: j.Record,
		Post: func(ctx context.Context, id string, r site.CallResult) error {
			return site.WithToken(ctx, source, func(token string) error { return client.PostResult(ctx, token, id, r) })
		},
	}
	if !o.produce || o.engine != site.ModeLocal {
		return nil
	}
	id, err := produce.ControllerID(dir)
	if err != nil {
		return fmt.Errorf("saving the controller id: %w", err)
	}
	caller.Writer = &produce.Writer{Control: exec.Control, ID: id}
	planner := &produce.Planner{Gate: gate, Ask: func(ctx context.Context, cargo, industry json.RawMessage) (plan json.RawMessage, err error) {
		err = site.WithToken(ctx, source, func(token string) error {
			plan, err = client.Plan(ctx, token, cargo, industry)
			return err
		})
		return plan, err
	}}
	state := produce.NewStateFile(dir)
	saved, err := state.Load()
	if err != nil {
		// The bridge goes on without producing and says why.
		gate.Broken, gate.Detail = produce.BrokenText, err.Error()
		return nil
	}
	loop.Produce.Engine = produce.NewLocal(caller, planner, feed, saved, engine.Config{Persist: state.Save, ActionsPerTick: o.actionsPerTick, ActionPause: o.actionPause})
	return nil
}

// showProduction prints the four layers that let the bridge act, and what it
// makes of them.
func showProduction(stdout io.Writer, s *produce.Status) {
	if s == nil {
		return
	}
	line := func(name, text string) { fmt.Fprintf(stdout, "  %s: %s\n", name, printable(text)) }
	fmt.Fprintf(stdout, "production: %s\n", printable(s.Engine))
	line("pairing in the game", s.Pairing)
	line("link to the site", s.Link)
	line("this computer", s.Local)
	line("on the site", s.Site)
	if len(s.Only) > 0 {
		line("only in modules", strings.Join(s.Only, ", "))
	}
	for _, waiting := range s.Waiting {
		line("the site says", waiting)
	}
	if s.PickUp != "" {
		line("picking up", s.PickUp)
	}
	if s.Last != nil {
		line("last decision", s.Last.At.Local().Format(time.DateTime)+" "+s.Last.Text)
	}
}

package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/produce"
	"github.com/dda777/lagrange-bridge/internal/remote"
	"github.com/dda777/lagrange-bridge/internal/site"
)

// factory is a game with two printers in which jobs run by the test's clock.
type factory struct {
	mu    sync.Mutex
	clock *clock
	calls []string
	args  []string
	jobs  map[string]*factoryJob
	next  int
	// modules are the printers; recipes from short on lack input, 0 means none
	// does.
	modules []string
	short   int
	// ship is added to the ids of the modules: another one is another ship.
	ship int
	// shop, if set, tells the recipes apart. ran holds the times of the jobs, made
	// how many were collected.
	shop *shop
	ran  [][2]time.Time
	made int
	// takes is how long a run lasts.
	takes time.Duration
	// lose has the answers of one command lost after it was carried out, deny has
	// it refused for lack of a scope.
	lose, deny string
	// unpaired, if set, is the answer to every call but those of control.
	unpaired string
	// full, if set, is the answer to a collect.
	full string
	// nearby is the answer to list_nearby, picked that to a pick-up.
	nearby, picked string
	// dock is the answer to get_dock_status.
	dock string
	// cargo, if set, is the answer to list_cargo, and recipes to list_recipes.
	cargo, recipes string
	// ships, if set, is the answer to get_ship_state.
	ships string
	// shows: jobs are not listed before.
	shows time.Time
	busy  int // calls under way
	// hold, if set, runs while a call is under way, before it takes effect.
	hold func(command string)
}

type factoryJob struct {
	id, recipe, runs int
	end              time.Time
}

const (
	printerA = "700000000002"
	printerB = "700000000003"
)

func newFactory(c *clock) *factory {
	return &factory{clock: c, modules: []string{printerA, printerB}, jobs: map[string]*factoryJob{}, takes: 10 * second}
}

func (f *factory) Call(_ context.Context, command string, args map[string]json.RawMessage) (gp.Reply, error) {
	f.mu.Lock()
	if f.busy++; f.busy > 1 {
		panic("two game calls at once")
	}
	hold := f.hold
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.busy--; f.mu.Unlock() }()
	if hold != nil {
		hold(command)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	text, _ := json.Marshal(args)
	f.calls, f.args = append(f.calls, command), append(f.args, string(text))
	if f.unpaired != "" && !strings.HasPrefix(command, "control ") {
		return gp.Reply{Raw: json.RawMessage(`{"code":"` + f.unpaired + `"}`)}, nil
	}
	if command == f.deny {
		return gp.Reply{Raw: json.RawMessage(`{"code":"scope_denied"}`)}, nil
	}
	reply := f.answer(command, args)
	if command == f.lose {
		return gp.Reply{}, gp.ErrTimeout
	}
	return gp.Reply{Raw: json.RawMessage(reply)}, nil
}

func (f *factory) answer(command string, args map[string]json.RawMessage) string {
	refuse := func(reason string) string {
		return `{"data":{"code":"game_error","detail":{"reason":"` + reason + `"}}}`
	}
	module := strings.Trim(string(args["module_id"]), `"`)
	job := f.jobs[module]
	switch command {
	case "list_industry":
		var modules []string
		for _, id := range f.modules {
			text := "null"
			if j := f.jobs[id]; j != nil && !f.clock.Now().Before(f.shows) {
				state, left := "ready", 0.0
				if d := j.end.Sub(f.clock.Now()); d > 0 {
					state, left = "running", d.Seconds()
				}
				text = fmt.Sprintf(`{"job_id":%d,"recipe":"R%d","recipe_id":%d,"state":%q,"runs":%d,"runs_done":0,"seconds_left":%g,"started_by_you":true,"runs_produced":null,"consumed":[],"makes":[{"type_id":95325,"quantity":%d}]}`, j.id, j.recipe, j.recipe, state, j.runs, left, j.runs)
			}
			if f.ship != 0 {
				id, text = fmt.Sprint(f.ship, id[1:]), "null"
				id = strings.ReplaceAll(id, " ", "")
			}
			name := "Emergency Printer"
			if f.shop != nil {
				name = f.shop.names[len(modules)]
			}
			modules = append(modules, fmt.Sprintf(`{"module_id":%s,"name":%q,"kind":"printer","online":true,"job":%s}`, id, name, text))
		}
		return `{"modules":[` + strings.Join(modules, ",") + `]}`
	case "list_cargo":
		if f.cargo != "" {
			return f.cargo
		}
	case "list_recipes":
		if f.recipes != "" {
			return f.recipes
		}
		if f.shop != nil {
			return f.shop.recipe(string(args["recipe_id"]))
		}
		covered := 1000
		if recipe, _ := strconv.Atoi(string(args["recipe_id"])); f.short != 0 && recipe >= f.short {
			covered = 0
		}
		return fmt.Sprintf(`{"recipes":[{"recipe_id":%s,"name":"R%s","max_runs":%d,"runs_covered":%d,"run_seconds":%g,"outputs_per_run":[{"type_id":95325,"per_run":1}],"inputs_per_run":[]}]}`, args["recipe_id"], args["recipe_id"], covered, covered, f.takes.Seconds())
	case "start_job":
		if job != nil {
			return refuse("busy")
		}
		f.next++
		j := &factoryJob{id: f.next}
		json.Unmarshal(args["recipe_id"], &j.recipe)
		json.Unmarshal(args["runs"], &j.runs)
		j.end = f.clock.Now().Add(time.Duration(j.runs) * f.takes)
		if f.shop != nil {
			j.end = f.clock.Now().Add(time.Duration(j.runs) * f.shop.run[string(args["recipe_id"])])
		}
		f.ran = append(f.ran, [2]time.Time{f.clock.Now(), j.end})
		f.jobs[module] = j
		return fmt.Sprintf(`{"job_id":%d,"runs":%d}`, j.id, j.runs)
	case "collect_output":
		if job == nil || job.end.After(f.clock.Now()) {
			return refuse("nothing_made")
		}
		if f.full != "" {
			return f.full
		}
		delete(f.jobs, module)
		f.made++
		return `{"ok":true}`
	case "stack_all":
		return `{"ok":true}`
	case "list_nearby":
		if string(args["category_ids"]) != "[2,11,25]" {
			panic("ships are asked for")
		}
		return f.nearby
	case "get_dock_status":
		if len(args) != 0 {
			panic("get_dock_status takes no arguments")
		}
		return f.dock
	case "get_ship_state":
		if f.ships != "" {
			return f.ships
		}
	case "take", "loot", "list_container":
		return f.picked
	case "control status":
		return `{"draining":false,"required":false,"writer":null}`
	}
	return fixture(command)
}

func (f *factory) count(command string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == command {
			n++
		}
	}
	return n
}

// actions are the calls that changed the game.
func (f *factory) actions() int {
	return f.count("start_job") + f.count("collect_output") + f.count("stack_all")
}

// prodSite is fakeSite with production.
type prodSite struct {
	*fakeSite
	mu         sync.Mutex
	production *site.Production
	// holdTo: the site says that no job may be started before.
	holdTo  time.Time
	clock   *clock
	plan    string
	planErr error
	plans   int
	planned []string
	// planBy, if set, makes the plan from the industry the engine sends.
	planBy    func(industry string) string
	decisions []site.Decision
	results   []string
	// answers are the results whole, as they are sent.
	answers []site.CallResult
}

func (s *prodSite) PostState(ctx context.Context, token string, snap site.Snapshot) (site.Reply, error) {
	reply, err := s.fakeSite.PostState(ctx, token, snap)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil && s.production != nil {
		p := *s.production
		p.HoldStartsMs = max(0, s.holdTo.Sub(s.clock.Now()).Milliseconds())
		reply.Production = &p
	}
	return reply, err
}

func (s *prodSite) set(change func(p *site.Production)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s.production)
}

func (s *prodSite) kinds() (kinds []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.decisions {
		kinds = append(kinds, d.Kind)
	}
	return kinds
}

type prodRig struct {
	*harness
	factory *factory
	site    *prodSite
	gate    *produce.Gate
	dir     string
	perTick int // engine.Config.ActionsPerTick
}

func golden() string {
	b, err := os.ReadFile("../engine/testdata/engine-plan.golden.json")
	if err != nil {
		panic(err)
	}
	return string(b)
}

const doneFor = `{"summary":"Nothing left to make","remaining":[],"printOrder":[],"goal":"1700000000000"}`

// newProdRig is a loop started with --produce and, for mode local, --engine
// local, against a site where production runs in that mode.
func newProdRig(t *testing.T, mode string, change ...func(*prodRig)) *prodRig {
	h := newHarness(t)
	r := &prodRig{harness: h, factory: newFactory(h.clock), dir: h.loop.StateDir}
	r.site = &prodSite{fakeSite: h.site, clock: h.clock, plan: golden(), production: &site.Production{State: "running", Mode: mode, Goal: "1700000000000"}}
	r.gate = &produce.Gate{Local: true, Engine: mode, Clock: h.clock, Scope: func() ([]string, error) { return []string{"bridge:read", "bridge:produce"}, nil }}
	h.loop.GP, h.loop.Site = r.factory, r.site
	for _, f := range change {
		f(r)
	}
	r.connect()
	return r
}

// connect builds what cmd builds; a second time it is a restarted bridge.
func (r *prodRig) connect() {
	caller := &produce.Caller{Game: r.factory, Gate: r.gate, Clock: r.clock}
	caller.Writer = &produce.Writer{ID: "lagrange-bridge-0", Control: func(ctx context.Context, subcommand, _ string) (gp.Reply, error) {
		return r.factory.Call(ctx, "control "+subcommand, nil)
	}}
	feed := &produce.Feed{Clock: r.clock, Post: func(_ context.Context, d []site.Decision) (int, error) {
		r.site.mu.Lock()
		defer r.site.mu.Unlock()
		r.site.decisions = append(r.site.decisions, d...)
		return 0, nil
	}}
	r.loop.Produce = &produce.Unit{Gate: r.gate, Feed: feed, Caller: caller}
	if r.gate.Engine == site.ModeLocal && r.gate.Local {
		file := produce.NewStateFile(r.dir)
		saved, err := file.Load()
		if err != nil {
			r.t.Fatal(err)
		}
		planner := &produce.Planner{Gate: r.gate, Ask: func(_ context.Context, cargo, industry json.RawMessage) (json.RawMessage, error) {
			r.site.mu.Lock()
			defer r.site.mu.Unlock()
			r.site.plans++
			r.site.planned = append(r.site.planned, string(industry))
			if !strings.Contains(string(cargo), "item_id") {
				r.t.Error("the plan needs the stacks")
			}
			if r.site.planBy != nil {
				return json.RawMessage(r.site.planBy(string(industry))), nil
			}
			return json.RawMessage(r.site.plan), r.site.planErr
		}}
		r.loop.Produce.Engine = produce.NewLocal(caller, planner, feed, saved, engine.Config{Persist: file.Save, ActionsPerTick: r.perTick})
	}
	r.loop.Calls = &remote.Calls{Game: caller, Produce: r.gate.Local, Loot: r.gate.Loot, Allowed: r.gate.Serve, Store: remote.NewFileStore(r.dir), Clock: r.clock,
		Post: func(_ context.Context, id string, result site.CallResult) error {
			r.site.mu.Lock()
			defer r.site.mu.Unlock()
			r.site.results = append(r.site.results, result.Kind+" "+string(result.Reply))
			r.site.answers = append(r.site.answers, result)
			return nil
		}}
	r.loop.prepare()
}

// pass runs the loop, without its goroutines, for d.
func (r *prodRig) pass(d time.Duration) {
	r.t.Helper()
	ctx := context.Background()
	for end := r.clock.Now().Add(d); ; {
		r.loop.work(ctx)
		if !r.clock.Now().Before(r.loop.nextTick) {
			r.tick()
		}
		next := r.loop.nextTick
		if at, ok := r.loop.nextWork(); ok && at.Before(next) {
			next = at
		}
		if next.After(end) {
			r.clock.advance(max(0, end.Sub(r.clock.Now()))) // Calls may take time in a test.
			return
		}
		r.clock.advance(max(0, next.Sub(r.clock.Now())))
	}
}

func (r *prodRig) wantActions(n int) {
	r.t.Helper()
	if got := r.factory.actions(); got != n {
		r.t.Errorf("%d actions, want %d: %q", got, n, r.factory.calls)
	}
}

func TestLocalEngineMakesThePlan(t *testing.T) {
	r := newProdRig(t, "local")
	r.pass(2 * time.Minute)
	if r.factory.count("start_job") < 2 {
		t.Fatalf("%q\n%s", r.factory.calls, r.log.String())
	}
	i := slices.Index(r.factory.calls, "start_job")
	if want := `{"item_ids":[720000000047],"module_id":700000000002,"recipe_id":66,"runs":14}`; r.factory.args[i] != want {
		t.Errorf("started %s", r.factory.args[i])
	}
	r.site.mu.Lock()
	r.site.plan = doneFor
	r.site.mu.Unlock()
	r.pass(10 * time.Minute)
	if len(r.factory.jobs) != 0 || r.factory.count("collect_output") != r.factory.count("start_job") {
		t.Errorf("%q", r.factory.calls)
	}
	kinds := r.site.kinds()
	if !slices.Contains(kinds, "started") || !slices.Contains(kinds, "collected") || !slices.Contains(kinds, "replanned") || slices.Contains(kinds, "errors") {
		t.Errorf("%q", kinds)
	}
	s := r.site.last(t)
	if s.Bridge.Engine != "local" || s.Industry == nil || *s.IndustryAt < s.At-15_000 {
		t.Errorf("%+v", s)
	}
	r.loop.writeStatus(true)
	if p := r.status().Production; p == nil || p.Engine != "producing" || p.Pairing != "ok" || p.Link != "ok" || p.Last == nil {
		t.Errorf("%+v", p)
	}
}

func TestNothingIsDoneWhileALayerIsMissing(t *testing.T) {
	for name, change := range map[string]func(*prodRig){
		"paused":              func(r *prodRig) { r.site.production.State = "paused" },
		"idle":                func(r *prodRig) { r.site.production.State = "idle" },
		"not said":            func(r *prodRig) { r.site.production = nil },
		"engine on the site":  func(r *prodRig) { r.site.production.Mode = "server" },
		"bridge for the site": func(r *prodRig) { r.gate.Engine = "server" },
		"no local switch":     func(r *prodRig) { r.gate.Local = false },
		"no right in the link": func(r *prodRig) {
			r.gate.Scope = func() ([]string, error) { return []string{"bridge:read"}, nil }
		},
		"saved state damaged": func(r *prodRig) { r.gate.Broken = "the saved state cannot be read" },
		"site never answers":  func(r *prodRig) { r.harness.site.down = true },
	} {
		t.Run(name, func(t *testing.T) {
			r := newProdRig(t, "local", change)
			r.factory.jobs[printerA] = &factoryJob{id: 9, recipe: 1, runs: 1, end: r.clock.Now()}
			r.pass(5 * time.Minute)
			r.wantActions(0)
			if r.site.plans != 0 {
				t.Errorf("%d plans", r.site.plans)
			}
			if name == "engine on the site" || name == "bridge for the site" {
				r.loop.writeStatus(true)
				if p := r.status().Production; !strings.Contains(p.Engine, "--engine local") || !strings.Contains(r.log.String(), "--engine local") || !slices.Equal(r.site.kinds(), []string{"errors"}) {
					t.Errorf("%+v %q", p, r.site.kinds())
				}
			}
		})
	}
}

// Without --produce the bridge calls the game exactly as one that knows nothing
// of production, even if the site asks it to act.
func TestWithoutTheLocalSwitchNothingChanges(t *testing.T) {
	plain := newProdRig(t, "local")
	plain.loop.Produce, plain.loop.Calls = nil, nil
	plain.pass(5 * time.Minute)
	off := newProdRig(t, "local", func(r *prodRig) { r.gate.Local = false })
	off.pass(5 * time.Minute)
	if !slices.Equal(plain.factory.calls, off.factory.calls) || !slices.Equal(plain.game.calls, off.game.calls) {
		t.Errorf("%q\n%q", plain.factory.calls, off.factory.calls)
	}
	if off.site.last(t).Bridge.Engine != "none" || strings.Contains(off.log.String(), "production") {
		t.Error(off.log.String())
	}
}

func TestSilentSiteStopsNewJobsOnly(t *testing.T) {
	r := newProdRig(t, "local")
	r.factory.takes = 20 * second // The first two jobs last 280 and 300 s.
	r.pass(time.Minute)
	if r.factory.count("start_job") != 2 {
		t.Fatalf("%q", r.factory.calls)
	}
	r.harness.site.setDown(true)
	r.pass(10 * time.Minute)
	if r.factory.count("start_job") != 2 || r.factory.count("collect_output") != 2 {
		t.Errorf("%q", r.factory.calls)
	}
	stacks := r.factory.count("stack_all")
	if !strings.Contains(r.log.String(), "the site has not answered for 2 minutes") {
		t.Error(r.log.String())
	}
	r.harness.site.setDown(false)
	r.pass(2 * time.Minute)
	if r.factory.count("start_job") < 4 || r.factory.count("stack_all") > stacks+1 {
		t.Errorf("does not go on: %q", r.factory.calls)
	}
	if kinds := r.site.kinds(); !slices.Contains(kinds, "no_plan") {
		t.Errorf("%q", kinds)
	}
}

func TestPauseStopsAtOnceAndContinueGoesOn(t *testing.T) {
	r := newProdRig(t, "local")
	r.pass(time.Minute)
	r.site.set(func(p *site.Production) { p.State = "paused" })
	r.pass(15 * second)
	n := r.factory.actions()
	r.pass(10 * time.Minute)
	r.wantActions(n)
	r.site.set(func(p *site.Production) { p.State = "running" })
	r.pass(2 * time.Minute)
	if r.factory.count("collect_output") < 2 {
		t.Errorf("%q", r.factory.calls)
	}
}

func TestEngineChangesHandsWithoutTwoAtOnce(t *testing.T) {
	r := newProdRig(t, "local")
	r.pass(time.Minute)
	r.site.set(func(p *site.Production) { p.Mode = "server" })
	r.pass(15 * second)
	n := r.factory.actions()
	r.pass(10 * time.Minute)
	r.wantActions(n)
}

func TestRestartKeepsTheJobs(t *testing.T) {
	r := newProdRig(t, "local")
	r.pass(time.Minute)
	started := r.factory.count("start_job")
	if started != 2 {
		t.Fatalf("%q", r.factory.calls)
	}
	r.site.plan = doneFor
	r.connect()
	r.pass(10 * time.Minute)
	if r.factory.count("collect_output") != 2 || slices.Contains(r.site.kinds(), "foreign_job") {
		t.Errorf("%q %q", r.factory.calls, r.site.kinds())
	}
}

func TestUnsavableStateStartsNothing(t *testing.T) {
	r := newProdRig(t, "local")
	if err := os.Mkdir(r.dir+"/engine.json", 0o700); err != nil {
		t.Fatal(err)
	}
	// Restore was done before; from now on no save succeeds.
	r.pass(5 * time.Minute)
	if r.factory.count("start_job") != 0 || !slices.Contains(r.site.kinds(), "errors") {
		t.Errorf("%q %q", r.factory.calls, r.site.kinds())
	}
}

func TestMissingScopeStopsProduction(t *testing.T) {
	r := newProdRig(t, "local")
	r.factory.deny = "start_job"
	r.pass(20 * time.Minute)
	if r.factory.count("start_job") != 1 {
		t.Errorf("%q", r.factory.calls)
	}
	r.loop.writeStatus(true)
	if p := r.status().Production; !strings.Contains(p.Engine, "pair --produce") || !strings.HasPrefix(p.Pairing, "refused") || !slices.Contains(r.site.kinds(), "errors") {
		t.Errorf("%+v %q", p, r.site.kinds())
	}
	r.factory.deny = ""
	r.site.set(func(p *site.Production) { p.Resume++ })
	r.pass(2 * time.Minute)
	if r.factory.count("start_job") < 2 {
		t.Error("continue does not go on")
	}
}

func TestLostActionsLeaveTheGameAlone(t *testing.T) {
	r := newProdRig(t, "local")
	r.factory.lose = "start_job"
	r.pass(8 * time.Minute)
	// Each start was carried out and its answer lost: the job is recognized and
	// not started again.
	byModule := map[string]int{}
	for i, c := range r.factory.calls {
		if c == "start_job" {
			byModule[r.factory.args[i]]++
		}
	}
	for args, n := range byModule {
		if n > 1 && r.factory.count("collect_output") == 0 {
			t.Errorf("%d times %s", n, args)
		}
	}
	at := slices.Index(r.factory.calls, "start_job")
	if at < 0 || slices.Contains(r.site.kinds(), "foreign_job") || !slices.Contains(r.site.kinds(), "start_unconfirmed") {
		t.Errorf("%q %q", r.factory.calls, r.site.kinds())
	}
	if !strings.Contains(r.log.String(), "it did not answer the engine") {
		t.Error("the bridge's own readings do not leave the game alone")
	}
}

func TestAnotherShipWaitsForThePilot(t *testing.T) {
	r := newProdRig(t, "local")
	r.pass(time.Minute)
	n := r.factory.actions()
	r.factory.ship = 8
	r.site.plan = `{"printOrder":[{"module":"P #800000000002","item":"A","recipeId":66,"runs":6}],"goal":"1700000000000"}`
	r.pass(20 * time.Minute)
	r.wantActions(n)
	r.loop.writeStatus(true)
	if p := r.status().Production; !strings.HasPrefix(p.Engine, "waiting for you: ") || !slices.Contains(r.site.kinds(), "waiting_pilot") {
		t.Errorf("%+v %q", p, r.site.kinds())
	}
	r.site.set(func(p *site.Production) { p.Resume++ })
	r.pass(2 * time.Minute)
	if r.factory.actions() == n {
		t.Error("continue does not go on")
	}
}

func TestOnlyOneModule(t *testing.T) {
	r := newProdRig(t, "local", func(r *prodRig) { r.gate.Only = []string{printerB} })
	r.pass(10 * time.Minute)
	for i, c := range r.factory.calls {
		if (c == "start_job" || c == "collect_output") && !strings.Contains(r.factory.args[i], printerB) {
			t.Errorf("%s %s", c, r.factory.args[i])
		}
	}
	if r.factory.count("start_job") == 0 {
		t.Error("nothing started")
	}
}

// planFor gives each module one step it can start and waiting ones it cannot:
// recipes from 1000 on lack input.
func planFor(modules []string, startable bool, waiting int) string {
	var rows []string
	for i, id := range modules {
		if startable {
			rows = append(rows, fmt.Sprintf(`{"module":"P #%s","item":"A","recipeId":%d,"runs":6}`, id, 10+i))
		}
		for n := range waiting {
			rows = append(rows, fmt.Sprintf(`{"module":"P #%s","item":"B","recipeId":%d,"runs":6}`, id, 1000+i*waiting+n))
		}
	}
	return `{"printOrder":[` + strings.Join(rows, ",") + `],"goal":"1700000000000"}`
}

// What the README says about the load: ten simulated minutes of each case.
func TestLocalEngineCallBudget(t *testing.T) {
	printers := func(n int) (ids []string) {
		for i := range n {
			ids = append(ids, fmt.Sprintf("7000000000%02d", i+2))
		}
		return ids
	}
	for _, c := range []struct {
		name      string
		modules   int
		takes     time.Duration
		startable bool
		waiting   int // recipes without input, per module
		most      int // calls in ten minutes
	}{
		{"two modules, long jobs", 2, time.Hour, true, 0, 120},
		{"two modules, short jobs, recipes waiting", 2, 10 * second, true, 3, 400},
		{"twelve modules", 12, 10 * second, true, 0, 600},
		{"nothing can start, 60 recipes waiting", 12, time.Hour, false, 5, 480},
	} {
		r := newProdRig(t, "local", func(r *prodRig) {
			r.factory.modules, r.factory.takes, r.factory.short = printers(c.modules), c.takes, 1000
			r.site.plan = planFor(r.factory.modules, c.startable, c.waiting)
		})
		r.pass(3 * time.Minute)
		used, worst := map[string]int{}, 0
		r.factory.calls = nil
		for range 10 {
			if c.takes < time.Minute {
				r.site.set(func(p *site.Production) { p.Resume++ }) // A budget without end.
			}
			before := len(r.factory.calls)
			r.pass(time.Minute)
			worst = max(worst, len(r.factory.calls)-before)
		}
		for _, call := range r.factory.calls {
			used[call]++
		}
		t.Logf("%s: %d calls in 10 min, at most %d in one, %v", c.name, len(r.factory.calls), worst, used)
		if len(r.factory.calls) > c.most {
			t.Errorf("%s: %d calls, at most %d", c.name, len(r.factory.calls), c.most)
		}
		// 9 readings and 4 checks in each, the rest is what the actions take: three calls, and
		// a reading for a few of them. A call takes no time here; in the game it takes about a
		// second, and there are never two at once, see TestFiveModulesWorkSideBySide.
		if worst > 90 {
			t.Errorf("%s: %d calls in a minute", c.name, worst)
		}
		if c.startable && c.takes < time.Minute && used["start_job"] < 8 {
			t.Errorf("%s: only %d jobs", c.name, used["start_job"])
		}
	}
}

// The site's server drives the bridge.

const callOne = "AAAAAAAAAAAAAAAAAAAAAA"

func (r *prodRig) call(c conn, id, command, args string, sent time.Time) {
	data := fmt.Sprintf(`{"id":%q,"command":%q,"arguments":%s,"sentAt":%d,"expiresAt":%d}`, id, command, args, sent.UnixMilli(), sent.UnixMilli()+30_000)
	select {
	case c.events <- site.ServerEvent{Name: "call", ID: id, Data: json.RawMessage(data)}:
	case <-time.After(5 * time.Second):
		r.t.Fatal("the stream does not read")
	}
}

func (r *prodRig) hello(c conn) {
	c.events <- site.ServerEvent{Name: "hello", Data: json.RawMessage(fmt.Sprintf(`{"pollMs":15000,"serverTime":%d}`, r.clock.Now().UnixMilli()))}
}

func (r *prodRig) results(n int) []string {
	r.t.Helper()
	var got []string
	eventually(r.t, fmt.Sprintf("result %d", n), func() bool {
		r.site.mu.Lock()
		defer r.site.mu.Unlock()
		got = slices.Clone(r.site.results)
		return len(got) >= n
	})
	return got
}

const startOne = `{"module_id":700000000002,"recipe_id":66,"runs":2}`

func TestServerCallIsExecutedOnce(t *testing.T) {
	r := newProdRig(t, "server")
	r.start()
	c := r.conn()
	r.hello(c)
	r.posted(1)
	sent := r.clock.Now()
	r.call(c, callOne, "start_job", startOne, sent)
	if got := r.results(1); got[0] != `ok {"job_id":1,"runs":2}` {
		t.Fatalf("%q", got)
	}
	// The connection breaks and the site sends the call again.
	c.end <- errors.New("broken")
	r.clock.await(t, second)
	r.clock.advance(second)
	c = r.conn()
	r.hello(c)
	r.call(c, callOne, "start_job", startOne, sent)
	if got := r.results(2); got[1] != got[0] {
		t.Errorf("%q", got)
	}
	r.call(c, "BBBBBBBBBBBBBBBBBBBBBB", "collect_output", `{"module_id":700000000002}`, sent.Add(-time.Minute))
	if got := r.results(3); got[2] != `expired {}` {
		t.Errorf("%q", got)
	}
	r.wantActions(1)
}

func TestServerCallAfterARestart(t *testing.T) {
	r := newProdRig(t, "server")
	r.factory.lose = "start_job"
	stop, _ := r.start()
	c := r.conn()
	r.hello(c)
	r.posted(1)
	sent := r.clock.Now()
	r.call(c, callOne, "start_job", startOne, sent)
	if got := r.results(1); got[0] != `pipe {}` {
		t.Fatalf("%q", got)
	}
	stop()
	r.connect()
	r.loop.nextTick = time.Time{}
	r.start()
	r.results(2)
	c = r.conn()
	r.hello(c)
	r.call(c, callOne, "start_job", startOne, sent)
	if got := r.results(3); got[1] != `pipe {}` || got[2] != `pipe {}` {
		t.Errorf("%q", got)
	}
	r.wantActions(1)
}

func TestServerCallsNeedEveryLayer(t *testing.T) {
	for name, change := range map[string]func(*prodRig){
		"no local switch":     func(r *prodRig) { r.gate.Local = false },
		"the engine is here":  func(r *prodRig) { r.gate.Engine, r.site.production.Mode = "local", "local" },
		"site in local mode":  func(r *prodRig) { r.site.production.Mode = "local" },
		"site paused":         func(r *prodRig) { r.site.production.State = "paused" },
		"another module only": func(r *prodRig) { r.gate.Only = []string{"5"} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newProdRig(t, "server", change, func(r *prodRig) { r.site.plan, r.site.planErr = "", errors.New("no plan") })
			r.start()
			c := r.conn()
			r.hello(c)
			r.posted(1)
			r.call(c, callOne, "start_job", startOne, r.clock.Now())
			if got := r.results(1); got[0] != `not_allowed {}` {
				t.Errorf("%q", got)
			}
			if n := r.factory.count("start_job"); n != 0 {
				t.Errorf("%d starts", n)
			}
		})
	}
}

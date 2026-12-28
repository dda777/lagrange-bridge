package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/gp"
)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

type gameCall struct {
	at      time.Time
	command string
	args    map[string]json.RawMessage
}

func (c gameCall) String() string {
	args, _ := json.Marshal(c.args)
	return c.command + string(args)
}

// answer is a scripted outcome of one call. then changes the game: with an
// error it is an action that was executed although its reply was lost.
type answer struct {
	raw  string
	err  error
	then func()
}

type facility struct {
	id     string // raw JSON
	name   string
	online bool
	job    string // raw JSON, empty if free
}

type recipe struct {
	covered, maxRuns int
	missing          string
}

// game is a fake gp.Caller: scripted answers first, then a simple simulation.
type game struct {
	t       *testing.T
	clock   *fakeClock
	modules []*facility
	recipes map[string]recipe
	script  map[string][]answer
	// refuse, if set, names the reason to refuse a call for.
	refuse func(command string, args map[string]json.RawMessage) string
	calls  []gameCall
	jobs   int
	// cargo is the reply to list_cargo; no items if it is empty.
	cargo string
	// needs, if set, is the room every collect asks for and does not find.
	needs float64
	// hold, if set, is where the recipes with a single input take it from.
	hold *oreHold
}

// oreHold has stacks of ore, and what one run of a recipe takes of which.
type oreHold struct {
	have map[string]int    // by ore
	from map[string]string // recipe -> ore
	per  int
	// trait names a recipe whose input is any item with a trait, and not a type.
	trait string
	// late: list_recipes does not know of the last starts.
	late  bool
	shown map[string]int
}

func (h *oreHold) recipe(id string, most int) string {
	ore := h.from[id]
	n := h.have[ore]
	if h.late {
		n = h.shown[ore]
	}
	name, typeID := "Ore", ore
	if id == h.trait {
		name, typeID = "Any item carrying: Weight", "null"
	}
	return fmt.Sprintf(`{"recipes":[{"recipe_id":%s,"name":"R%s","max_runs":%d,"runs_covered":%d,"run_seconds":10.0,"inputs_per_run":[{"name":%q,"type_id":%s,"per_run":%d.0,"you_have":%d.0,"stacks":[{"item_id":7%s}]}]}]}`,
		id, id, most, n/h.per, name, typeID, h.per, n, ore)
}

func gameError(reason, detail string) string {
	return fmt.Sprintf(`{"code":"game_error","data":{"code":"game_error","detail":{"reason":%q%s}}}`, reason, detail)
}

func job(id, recipeID, state string, runs int, mine bool) string {
	return fmt.Sprintf(`{"job_id":%s,"recipe":"R%s","recipe_id":%s,"state":%q,"runs":%d.0,"runs_done":0.0,"seconds_left":60.0,"started_by_you":%v}`, id, recipeID, recipeID, state, runs, mine)
}

func (g *game) Call(_ context.Context, command string, args map[string]json.RawMessage) (gp.Reply, error) {
	g.t.Helper()
	if err := allow.Check(command, args, allow.Produce); err != nil {
		g.t.Errorf("a call the allow list refuses: %v", err)
		return gp.Reply{}, err
	}
	g.calls = append(g.calls, gameCall{g.clock.now, command, args})
	if queue := g.script[command]; len(queue) > 0 {
		g.script[command] = queue[1:]
		if queue[0].then != nil {
			queue[0].then()
		}
		return gp.Reply{Raw: json.RawMessage(queue[0].raw)}, queue[0].err
	}
	if g.refuse != nil {
		if reason := g.refuse(command, args); reason != "" {
			return gp.Reply{Raw: json.RawMessage(gameError(reason, ""))}, nil
		}
	}
	return gp.Reply{Raw: json.RawMessage(g.simulate(command, args))}, nil
}

func (g *game) simulate(command string, args map[string]json.RawMessage) string {
	switch command {
	case "list_industry":
		rows := []string{}
		for _, m := range g.modules {
			job := m.job
			if job == "" {
				job = "null"
			}
			rows = append(rows, fmt.Sprintf(`{"module_id":%s,"name":%q,"online":%v,"job":%s}`, m.id, m.name, m.online, job))
		}
		return `{"modules":[` + strings.Join(rows, ",") + `]}`
	case "list_cargo":
		return cmp.Or(g.cargo, `{"items":[]}`)
	case "list_recipes":
		id := string(args["recipe_id"])
		r, ok := g.recipes[id]
		if !ok {
			return gameError("unknown_recipe", "")
		}
		if g.hold != nil {
			return g.hold.recipe(id, r.maxRuns)
		}
		return fmt.Sprintf(`{"module_id":%s,"recipes":[{"recipe_id":%s,"name":"R%s","max_runs":%d,"runs_covered":%d,"inputs_per_run":[{"name":"Ore","per_run":10.0,"you_have":%d.0}]}]}`,
			args["module_id"], id, id, r.maxRuns, r.covered, 10*r.covered)
	case "start_job":
		if h := g.hold; h != nil {
			ore, takes := h.from[string(args["recipe_id"])], h.per*atoi(args["runs"])
			if h.have[ore] < takes {
				return gameError("missing_input", "")
			}
			h.have[ore] -= takes
		}
		g.jobs++
		id := fmt.Sprint(9000 + g.jobs)
		g.module(string(args["module_id"])).job = job(id, string(args["recipe_id"]), "running", atoi(args["runs"]), true)
		return fmt.Sprintf(`{"job_id":%s,"runs":%s.0,"recipe":"R%s"}`, id, args["runs"], args["recipe_id"])
	case "collect_output":
		if g.needs > 0 {
			h, _ := readHold(json.RawMessage(g.simulate("list_cargo", nil)))
			return noRoom(g.needs, h.total).raw
		}
		g.module(string(args["module_id"])).job = ""
		return `{"items":[]}`
	case "stack_all":
		return `{"ok":true}`
	}
	g.t.Errorf("unexpected %s", command)
	return `{}`
}

func atoi(raw json.RawMessage) (n int) {
	_ = json.Unmarshal(raw, &n)
	return n
}

func (g *game) module(id string) *facility {
	for _, m := range g.modules {
		if m.id == id {
			return m
		}
	}
	g.t.Fatalf("no module %s", id)
	return nil
}

func (g *game) finish(id string) {
	m := g.module(id)
	m.job = strings.Replace(m.job, `"running"`, `"ready"`, 1)
}

func (g *game) on(command string, answers ...answer) {
	g.script[command] = append(g.script[command], answers...)
}

func (g *game) all(command string) []gameCall {
	var got []gameCall
	for _, c := range g.calls {
		if c.command == command {
			got = append(got, c)
		}
	}
	return got
}

func (g *game) actions() []gameCall {
	var got []gameCall
	for _, c := range g.calls {
		if class, _ := allow.ClassOf(c.command); class == allow.Produce {
			got = append(got, c)
		}
	}
	return got
}

// gpKilled stands for a call that the end of the program cut short.
var gpKilled = gp.ErrTimeout

type fakePlanner struct {
	// ask, if set, answers instead of plan.
	ask      func(industry json.RawMessage) Plan
	plan     Plan
	err      error
	calls    int
	industry json.RawMessage
}

func (p *fakePlanner) Plan(_ context.Context, _, industry json.RawMessage) (Plan, error) {
	p.calls++
	p.industry = industry
	plan := p.plan
	if p.ask != nil {
		plan = p.ask(industry)
	}
	plan.Steps = slices.Clone(plan.Steps)
	return plan, p.err
}

type rig struct {
	t       *testing.T
	game    *game
	planner *fakePlanner
	clock   *fakeClock
	control Control
	feed    []Decision
	*Engine
}

// jobsIn reads the runs of the jobs and the names of the free modules, as the
// site's planner does.
func jobsIn(industry json.RawMessage) (runs int, free []string) {
	var reply struct {
		Modules []struct {
			ID   json.RawMessage `json:"module_id"`
			Name string          `json:"name"`
			Job  *struct {
				Runs float64 `json:"runs"`
			} `json:"job"`
		} `json:"modules"`
	}
	_ = json.Unmarshal(industry, &reply)
	for _, m := range reply.Modules {
		if m.Job != nil {
			runs += int(m.Job.Runs)
		} else if m.Name != "" {
			free = append(free, string(m.ID))
		}
	}
	return runs, free
}

// The tests run with the pace of the default. Those that are about the time between two
// actions set the old one, a single action in a tick, and ENGINE_ONE_ACTION=1 sets it
// for all of them.
func oneAction() bool { return os.Getenv("ENGINE_ONE_ACTION") != "" }

// newRig has one free module "1" and recipe 7 with plenty of input. The first
// stack_all is taken as done, so that it does not take the first action.
func newRig(t *testing.T, steps ...Step) *rig {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	r := &rig{t: t, clock: clock, planner: &fakePlanner{plan: Plan{Steps: steps}}, control: Control{State: StateRunning, Goal: "goal"}}
	r.game = &game{t: t, clock: clock, script: map[string][]answer{},
		modules: []*facility{{id: "1", name: "Printer", online: true}},
		recipes: map[string]recipe{"7": {covered: 100, maxRuns: 50}}}
	r.Engine = &Engine{GP: r.game, Planner: r.planner, Clock: clock,
		Emit:    func(d Decision) { r.feed = append(r.feed, d) },
		Control: func() Control { return r.control }}
	r.stacked = clock.now
	if oneAction() {
		r.Config.ActionsPerTick = 1
	}
	return r
}

// tick ticks once more at the same moment after a tick that asked for a plan:
// such a tick does not act.
func (r *rig) tick() bool {
	r.t.Helper()
	plans := r.planner.calls
	done := r.once()
	if r.planner.calls != plans {
		done = r.once()
	}
	return done
}

func (r *rig) once() bool {
	r.t.Helper()
	done, err := r.Tick(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return done
}

// next makes one tick only.
func (r *rig) next(d time.Duration) bool {
	r.t.Helper()
	r.clock.now = r.clock.now.Add(d)
	return r.once()
}

// produce ticks for d in a game where every job is ready by the next tick.
func (r *rig) produce(d time.Duration) {
	r.t.Helper()
	for end := r.clock.now.Add(d); r.clock.now.Before(end); {
		for _, m := range r.game.modules {
			r.game.finish(m.id)
		}
		r.after(Tick)
	}
}

// runs adds up the runs of the starts the game has executed.
func (g *game) runs() (n int) {
	for _, c := range g.all("start_job") {
		n += atoi(c.args["runs"])
	}
	return n
}

func (g *game) add(id string) {
	g.modules = append(g.modules, &facility{id: id, name: "Printer", online: true})
}

func (r *rig) after(d time.Duration) bool {
	r.t.Helper()
	r.clock.now = r.clock.now.Add(d)
	return r.tick()
}

// run ticks at the usual interval for at least d.
func (r *rig) run(d time.Duration) {
	r.t.Helper()
	for end := r.clock.now.Add(d); r.clock.now.Before(end); {
		r.after(Tick)
	}
}

func (r *rig) kinds(kind string) []Decision {
	var got []Decision
	for _, d := range r.feed {
		if d.Kind == kind {
			got = append(got, d)
		}
	}
	return got
}

func (r *rig) wantCalls(command string, n int) []gameCall {
	r.t.Helper()
	got := r.game.all(command)
	if len(got) != n {
		r.t.Fatalf("%d calls of %s, want %d: %v", len(got), command, n, r.game.calls)
	}
	return got
}

func (r *rig) wantKind(kind string, n int) []Decision {
	r.t.Helper()
	got := r.kinds(kind)
	if len(got) != n {
		r.t.Fatalf("%d decisions %s, want %d: %+v", len(got), kind, n, r.feed)
	}
	return got
}

type fakeWriter struct {
	status     WriterStatus
	claimErr   error
	releaseErr error
	log        []string
	game       *game
	failing    bool
	dead       bool // released with a cancelled context
}

func (w *fakeWriter) note(what string) {
	w.log = append(w.log, fmt.Sprintf("%s@%d", what, len(w.game.actions())))
}

func (w *fakeWriter) Status(context.Context) (WriterStatus, error) {
	if w.failing {
		return WriterStatus{}, errors.New("no answer")
	}
	return w.status, nil
}

func (w *fakeWriter) Claim(context.Context) error {
	if w.claimErr != nil {
		return w.claimErr
	}
	w.note("claim")
	return nil
}

func (w *fakeWriter) Release(ctx context.Context) error {
	w.note("release")
	w.dead = w.dead || ctx.Err() != nil
	return w.releaseErr
}

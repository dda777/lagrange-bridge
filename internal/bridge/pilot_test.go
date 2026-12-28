package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

// byPilot has the loop take one call of the site, as the stream would hand it over,
// and gives its result. The loop's goroutines are not running.
func (r *prodRig) byPilot(origin, command, args string) string {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r.loop.Calls.Start(ctx)
	defer func() { cancel(); r.loop.Calls.Wait() }()
	now := r.clock.Now()
	r.loop.Calls.Hello(json.RawMessage(fmt.Sprintf(`{"serverTime":%d}`, now.UnixMilli())), now)
	r.site.mu.Lock()
	before := len(r.site.results)
	r.site.mu.Unlock()
	id := fmt.Sprintf("P%021d", before)
	r.loop.Calls.Accept(site.ServerEvent{Name: "call", ID: id, Data: json.RawMessage(fmt.Sprintf(
		`{"id":%q,"origin":%s,"command":%q,"arguments":%s,"sentAt":%d,"expiresAt":%d}`, id, origin, command, args, now.UnixMilli(), now.UnixMilli()+30_000))})
	r.loop.serve(ctx)
	return r.results(before + 1)[before]
}

const (
	pilot   = `"pilot"`
	outputA = `{"module_id":700000000002}`
)

func (r *prodRig) ready(module string, id int) {
	r.factory.jobs[module] = &factoryJob{id: id, recipe: 66, runs: 6, end: r.clock.Now()}
}

func TestThePilotMayCollectWhateverTheEngineDoes(t *testing.T) {
	for _, engine := range []string{"server", "local"} {
		for _, mode := range []string{"server", "local"} {
			for _, state := range []string{"idle", "paused", "running"} {
				t.Run(engine+" "+mode+" "+state, func(t *testing.T) {
					r := newProdRig(t, engine, func(r *prodRig) {
						r.site.production.Mode, r.site.production.State, r.site.plan = mode, state, doneFor
						r.site.production.Excluded = []string{printerA}
					})
					r.ready(printerA, 90)
					r.tick()
					if got := r.byPilot(pilot, "collect_output", outputA); got != `ok {}` {
						t.Error(got)
					}
					r.wantActions(1)
				})
			}
		}
	}
}

func TestThePilotsCallCanDoNothingElse(t *testing.T) {
	refused := func(r *prodRig, origin, command, args string) {
		r.t.Helper()
		if got := r.byPilot(origin, command, args); got != `not_allowed {}` {
			r.t.Errorf("%s %s %s: %s", origin, command, args, got)
		}
		r.wantActions(0)
	}
	for _, engine := range []string{"server", "local"} {
		r := newProdRig(t, engine)
		r.site.plan = doneFor
		r.ready(printerA, 90)
		r.tick()
		calls := len(r.factory.calls)
		for command, args := range map[string]string{
			"start_job": startOne, "stack_all": `{}`, "pause_job": outputA, "resume_job": outputA, "jettison": outputA,
			"list_industry": `{}`, "list_cargo": `{}`,
		} {
			refused(r, pilot, command, args)
		}
		for _, args := range []string{`{}`, `{"module_id":700000000002,"destination_id":5}`, `{"module_id":""}`, `{"module_id":null}`, `[]`, `null`} {
			refused(r, pilot, "collect_output", args)
		}
		// An origin of a later site.
		refused(r, `"agent"`, "collect_output", outputA)
		if len(r.factory.calls) != calls {
			t.Errorf("%q", r.factory.calls[calls:])
		}
	}
	for name, change := range map[string]func(*prodRig){
		"no local switch":     func(r *prodRig) { r.gate.Local = false },
		"another module only": func(r *prodRig) { r.gate.Only = []string{printerB} },
		"saved state damaged": func(r *prodRig) { r.gate.Broken = "x" },
		"no right in the link": func(r *prodRig) {
			r.gate.Scope = func() ([]string, error) { return []string{"bridge:read"}, nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newProdRig(t, "server", change)
			r.ready(printerA, 90)
			r.tick()
			refused(r, pilot, "collect_output", outputA)
		})
	}
	// The module it is limited to.
	r := newProdRig(t, "local", func(r *prodRig) { r.gate.Only, r.site.production.State = []string{printerA}, "idle" })
	r.ready(printerA, 90)
	r.tick()
	if got := r.byPilot(pilot, "collect_output", outputA); got != `ok {}` {
		t.Error(got)
	}
}

// What the game answered on 23.12.2026 to a collect into a full cargo.
const fullReply = `{"code":-32000,"data":{"code":"game_error","detail":{"game_reason":"DigitalChemistryJobError_DestinationFull","game_values":{"free":117.1345300608765,"required":128.0},"reason":"refused"}},"message":"The game refused it (DigitalChemistryJobError_DestinationFull: free 117.135, required 128)"}`

func TestAFullCargoReachesTheSiteWithItsNumbers(t *testing.T) {
	r := newProdRig(t, "local", func(r *prodRig) { r.site.production.State = "idle" })
	r.ready(printerA, 90)
	r.factory.full = fullReply
	r.tick()
	// The numbers and the codes, without the text of the game.
	const sent = `{"code":-32000,"data":{"code":"game_error","detail":{"game_reason":"DigitalChemistryJobError_DestinationFull","game_values":{"free":117.1345300608765,"required":128.0},"reason":"refused"}}}`
	if got := r.byPilot(pilot, "collect_output", outputA); got != "game "+sent {
		t.Error(got)
	}
	if r.factory.jobs[printerA] == nil {
		t.Error("the product is gone")
	}
	// The engine reads the same reply as a full cargo and does not try again.
	r = newProdRig(t, "local")
	r.pass(30 * second)
	r.factory.jobs[printerA].end, r.factory.full, r.site.plan = r.clock.Now(), strings.Replace(fullReply, "117.1345300608765", "207.9", 1), doneFor // What the cargo of the tests has.
	delete(r.factory.jobs, printerB)
	n := r.factory.count("collect_output")
	r.pass(10 * time.Minute)
	if n = r.factory.count("collect_output") - n; n != 1 || !slices.Contains(r.site.kinds(), "cargo_full") {
		t.Errorf("%d tries in 10 minutes, %+v", n, r.site.decisions)
	}
	if s := r.loop.Produce.Status().Engine; !strings.HasSuffix(s, "wait for room in the hold: 1") {
		t.Error(s)
	}
}

// goalOf6 makes the site plan 6 runs of one recipe in printer A, less what is in
// the cargo and in the modules, as the planner does.
func (r *prodRig) goalOf6(inCargo *int) {
	r.site.planBy = func(industry string) string {
		var in struct {
			Modules []struct {
				Job *struct{ Makes []struct{ Quantity int } }
			}
		}
		if err := json.Unmarshal([]byte(industry), &in); err != nil {
			r.t.Error(err)
		}
		left := 6 - *inCargo
		for _, m := range in.Modules {
			if m.Job != nil {
				left -= m.Job.Makes[0].Quantity
			}
		}
		if left <= 0 {
			return doneFor
		}
		return fmt.Sprintf(`{"printOrder":[{"module":"P #%s","item":"A","recipeId":66,"runs":%d}],"goal":"1700000000000"}`, printerA, left)
	}
}

// The pilot takes the output of the engine's own job before the engine does: while
// it is paused and has seen the job ready, or between two of its readings.
func TestTheEngineCopesWithItsJobCollectedByThePilot(t *testing.T) {
	for _, seen := range []bool{true, false} {
		r := newProdRig(t, "local")
		inCargo := 0
		r.goalOf6(&inCargo)
		r.pass(30 * second)
		if r.factory.count("start_job") != 1 || r.factory.jobs[printerA] == nil {
			t.Fatalf("%q", r.factory.calls)
		}
		if seen {
			r.site.set(func(p *site.Production) { p.State = "paused" })
			r.pass(2 * time.Minute)
		}
		r.factory.jobs[printerA].end = r.clock.Now()
		r.tick() // The site sees the job ready.
		if got := r.byPilot(pilot, "collect_output", outputA); got != `ok {}` {
			t.Fatal(got)
		}
		inCargo = 6
		r.site.set(func(p *site.Production) { p.State = "running" })
		r.pass(20 * time.Minute)
		if starts, collects := r.factory.count("start_job"), r.factory.count("collect_output"); starts != 1 || collects != 1 {
			t.Errorf("seen %v: %d starts, %d collects: %q", seen, starts, collects, r.factory.calls)
		}
		kinds := r.site.kinds()
		if slices.Contains(kinds, "collected") != seen || slices.Contains(kinds, "stuck") || slices.Contains(kinds, "errors") {
			t.Errorf("seen %v: %q", seen, kinds)
		}
		// It is still at work: the pilot has used the product up.
		inCargo = 0
		r.site.set(func(p *site.Production) { p.Goal, p.Resume = "1700000000001", 1 })
		r.pass(2 * time.Minute)
		if r.factory.count("start_job") < 2 {
			t.Errorf("does not go on: %q", r.factory.calls)
		}
	}
}

// A job started by hand holds the module; once the pilot has collected it, the
// engine uses the module and does not make its output again.
func TestTheEngineCopesWithAForeignJobCollectedByThePilot(t *testing.T) {
	r := newProdRig(t, "local")
	inCargo := 0
	r.goalOf6(&inCargo)
	r.ready(printerA, 90)
	r.factory.jobs[printerA].runs, r.factory.takes = 4, time.Minute
	r.pass(2 * time.Minute)
	r.wantActions(r.factory.count("stack_all"))
	if !slices.Contains(r.site.kinds(), "foreign_job") {
		t.Fatalf("%q", r.site.kinds())
	}
	if got := r.byPilot(pilot, "collect_output", outputA); got != `ok {}` {
		t.Fatal(got)
	}
	inCargo = 4
	r.pass(50 * second)
	if r.factory.count("start_job") != 1 || r.factory.jobs[printerA] == nil || r.factory.jobs[printerA].runs != 2 {
		t.Errorf("%q %+v", r.factory.calls, r.factory.jobs[printerA])
	}
}

// The game answers a click before the loop does anything else, and the site sees
// what came of it at once.
func TestTheSiteSeesTheClickAtOnce(t *testing.T) {
	r := newProdRig(t, "local", func(r *prodRig) { r.site.production.State = "idle" })
	r.ready(printerA, 90)
	r.tick()
	r.clock.advance(6 * second)
	posts := r.harness.site.count()
	r.byPilot(pilot, "collect_output", outputA)
	r.tick()
	if r.harness.site.count() != posts+1 || strings.Contains(string(r.harness.site.last(t).Industry), `"ready"`) {
		t.Errorf("%s", r.harness.site.last(t).Industry)
	}
}

func TestSpaceOfTheCargo(t *testing.T) {
	const totals = `{"items":[]}`
	bin := func(capacity, used, free, dedicated string) string {
		return fmt.Sprintf(`{"container_id":730000000001,"name":"My secret","capacity":%s,"used":%s,"free":%s,"dedicated":%s}`, capacity, used, free, dedicated)
	}
	for name, c := range map[string]struct{ containers, want string }{
		"one":       {bin("10", "4", "6", "false"), `{"items":[],"space":{"capacity":10,"used":4,"free":6,"largest":6}}`},
		"several":   {bin("349.8", "342.47", "7.33", "false") + "," + bin("349.8", "151.82", "197.98", "false"), `{"items":[],"space":{"capacity":699.6,"used":494.29,"free":205.31,"largest":197.98}}`},
		"dedicated": {bin("10", "4", "6", "false") + "," + bin("100", "0", "100", "true"), `{"items":[],"space":{"capacity":10,"used":4,"free":6,"largest":6}}`},
		"none":      {"", totals},
		"no number": {bin("10", "4", "6", "false") + "," + bin("10", "4", "null", "false"), totals},
		"a text":    {bin("10", "4", `"6"`, "false"), totals},
		// The game gives a free room below zero for a container filled past its room.
		"overfilled":    {bin("10", "14", "-4", "false") + "," + bin("10", "4", "6", "false"), `{"items":[],"space":{"capacity":20,"used":18,"free":6,"largest":6}}`},
		"used below 0":  {bin("10", "-1", "4", "false"), totals},
		"for what kind": {bin("10", "4", "6", "null"), totals},
	} {
		spaced, listed := withSpace([]byte(totals), []byte(`{"items":[],"containers":[`+c.containers+`]}`))
		if got := string(spaced); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
		if strings.Contains(string(listed), "My secret") || strings.Contains(string(listed), "730000000001") {
			t.Errorf("%s: %s", name, listed)
		}
	}
}

// One unit of an item cannot be split between containers: the site has to know
// the size and the free room of each, and nothing else about it.
func TestEachContainerIsListedByItsTwoNumbers(t *testing.T) {
	bin := func(capacity, free float64, dedicated bool) string {
		return fmt.Sprintf(`{"container_id":730000000001,"name":"Zz Hold","capacity":%v,"used":%v,"free":%v,"dedicated":%t}`, capacity, capacity-free, free, dedicated)
	}
	listed := func(containers ...string) string {
		_, got := withSpace([]byte(`{"items":[]}`), []byte(`{"items":[],"containers":[`+strings.Join(containers, ",")+`]}`))
		return string(got)
	}
	got := listed(bin(67, 1.0004, false), bin(349.8, 7.33, false), bin(900, 900, true), bin(349.8, 311.8, false), bin(67, 67, false))
	want := `{"items":[],"space":{"capacity":833.6,"used":446.47,"free":387.13,"largest":311.8,` +
		`"containers":[{"capacity":349.8,"free":311.8},{"capacity":349.8,"free":7.33},{"capacity":67,"free":67},{"capacity":67,"free":1}]}}`
	if got != want {
		t.Errorf("%s", got)
	}
	var many []string
	for i := range maxContainers + 3 {
		many = append(many, bin(float64(10+i), 1, false))
	}
	var cargo struct{ Space cargoSpace }
	if err := json.Unmarshal([]byte(listed(many...)), &cargo); err != nil {
		t.Fatal(err)
	}
	if c := cargo.Space.Containers; len(c) != maxContainers || c[0].Capacity != float64(10+maxContainers+2) {
		t.Errorf("%+v", c)
	}
}

// A site that does not know the field would refuse the whole snapshot.
func TestTheContainersGoOnlyToASiteThatTakesThem(t *testing.T) {
	h := newHarness(t)
	h.game.replies["list_cargo"] = `{"items":[],"containers":[` +
		`{"container_id":730000000001,"name":"Zz Hold","capacity":349.8,"used":38,"free":311.8,"dedicated":false},` +
		`{"container_id":730000000002,"name":"Zz Spare","capacity":67,"used":60,"free":7,"dedicated":false}]}`
	h.site.takesSpace = true
	h.tick()
	for range 3 {
		h.wait()
	}
	if s := h.site.last(t); strings.Contains(string(s.Cargo), "containers") {
		t.Fatalf("%s", s.Cargo)
	}
	h.site.takesContainers = true
	for range 2 {
		h.wait()
	}
	h.loop.forgetCargo()
	h.wait()
	want := `{"items":[],"space":{"capacity":416.8,"used":98,"free":318.8,"largest":311.8,"containers":[{"capacity":349.8,"free":311.8},{"capacity":67,"free":7}]}}`
	if s := h.site.last(t); string(s.Cargo) != want {
		t.Fatalf("%s", s.Cargo)
	}
	for _, s := range h.site.posts {
		body, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"Zz", "730000000001", "730000000002", "container_id", "dedicated"} {
			if strings.Contains(string(body), secret) {
				t.Errorf("%q is sent: %s", secret, body)
			}
		}
	}
}

// A site that does not know the field would refuse the whole snapshot.
func TestTheSpaceGoesOnlyToASiteThatTakesIt(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.wait()
	if s := h.site.last(t); strings.Contains(string(s.Cargo), "space") {
		t.Errorf("%s", s.Cargo)
	}
	h.site.takesSpace = true
	h.wait()
	h.wait()
	s := h.site.last(t)
	if !strings.Contains(string(s.Cargo), `"space":{"capacity":1049.4,"used":841.5,"free":207.9,"largest":197.98}`) {
		t.Fatalf("%s", s.Cargo)
	}
	for _, secret := range []string{"container", "Cargo Bin", "730000000001", "volume"} {
		if strings.Contains(string(s.Cargo), secret) {
			t.Errorf("%q is sent", secret)
		}
	}
	// The site goes back to a version without it.
	h.site.takesSpace = false
	h.site.refuse = func(s site.Snapshot) error {
		if strings.Contains(string(s.Cargo), "space") {
			return &site.APIError{Status: 400}
		}
		return nil
	}
	h.loop.forgetCargo()
	for range 3 {
		h.wait()
	}
	if s := h.site.last(t); !strings.HasPrefix(string(s.Cargo), `{"items":[`) && !s.CargoSame {
		t.Errorf("no cargo any more: %+v", s)
	}
}

// Between two actions of the engine the pilot collects a job by a click: the engine looks at
// the game again before its next action. A snapshot has its turn there as well.
func TestAClickBetweenTwoActionsMakesTheEngineReadAgain(t *testing.T) {
	r := newProdRig(t, "local", func(r *prodRig) {
		r.factory.takes = second
		r.factory.modules = append(r.factory.modules, "700000000004")
		r.site.plan = planFor(r.factory.modules, true, 0)
	})
	for r.factory.count("start_job") == 0 {
		r.loop.work(t.Context())
		if r.factory.count("start_job") == 0 {
			if r.clock.advance(100 * time.Millisecond); !r.clock.Now().Before(r.loop.nextTick) {
				r.tick()
			}
		}
	}
	if !r.loop.Produce.Engine.Next().Before(r.clock.Now().Add(2 * second)) {
		t.Fatal("the engine has nothing more to do")
	}
	r.clock.advance(second)
	r.byPilot(pilot, "collect_output", fmt.Sprintf(`{"module_id":%s}`, printerB))
	from := len(r.factory.calls)
	r.loop.work(t.Context())
	if got := r.factory.calls[from:]; len(got) == 0 || got[0] != "list_industry" {
		t.Errorf("%q", got)
	}
}

// The pilot presses Pause while the engine starts the first of three jobs: the site asks for a
// snapshot, and the next action waits for the answer to it, which says paused.
func TestAPauseBetweenTwoActionsHolds(t *testing.T) {
	r := newProdRig(t, "local", func(r *prodRig) {
		r.factory.modules = append(r.factory.modules, "700000000004")
		r.site.plan = planFor(r.factory.modules, true, 0)
	})
	r.factory.hold = func(command string) {
		if command == "start_job" {
			r.site.set(func(p *site.Production) { p.State = site.StatePaused })
			r.loop.polls.Add(1)
		}
	}
	r.pass(5 * time.Minute)
	if n := r.factory.count("start_job"); n != 1 {
		t.Errorf("%d starts", n)
	}
}

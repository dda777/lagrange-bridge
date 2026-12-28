package fleet

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

const testSecret = "0123456789abcdef0123456789abcdef"

// fastClock runs many times faster than the clock of the computer.
type fastClock struct {
	speed float64

	mu    sync.Mutex
	at    time.Time // the time it showed at since
	since time.Time // by the clock of the computer; zero while it stands still
}

func newFastClock(speed float64) *fastClock {
	now := time.Now()
	return &fastClock{speed: speed, at: now.Round(0), since: now}
}

func (c *fastClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.since.IsZero() {
		return c.at
	}
	return c.at.Add(time.Duration(float64(time.Since(c.since)) * c.speed))
}

// stopAt sets the clock to at, where it stands still until goOn. Its timers run on.
func (c *fastClock) stopAt(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at, c.since = at, time.Time{}
}

func (c *fastClock) goOn() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.since = time.Now()
}

type realTimer struct{ *time.Timer }

func (t realTimer) C() <-chan time.Time { return t.Timer.C }
func (t realTimer) Stop()               { t.Timer.Stop() }

func (c *fastClock) NewTimer(d time.Duration) wallclock.Timer {
	return realTimer{time.NewTimer(time.Duration(float64(d) / c.speed))}
}

// What may go wrong with a call. The names ending in "+" are of calls the game
// executes all the same.
const (
	lostAnswer  = "504+"      // the bridge never said that it was done
	lostCall    = "504"       // the bridge never got it
	lateCall    = "504 late+" // it is executed a minute after the answer
	pipeDone    = "pipe+"
	pipeLost    = "pipe"
	cutDone     = "cut+" // the connection ends without a reply
	cutBefore   = "cut"
	errorDone   = "500+"
	errorBefore = "500"
	expired     = "expired"     // the bridge took it too late
	queued      = "409 expired" // the api did not send it in time
	offline     = "409 offline"
	notSentKind = "not_sent"
	notAllowed  = "not_allowed"
	gameRefuses = "game"
	brokenJSON  = "json+"
)

type fakeJob struct {
	id     int
	recipe string
	runs   int
	end    time.Time
}

type fakePilot struct {
	id      string
	row     Account
	hidden  bool // not on the list: its bridge is offline
	want    map[string]int
	modules []string
	jobs    map[string]*fakeJob
	cargo   map[string]int
	holdTo  time.Time
	// holdStarts: the api says that no job may be started before, and refuses one.
	holdStarts time.Time
	heldStarts int
	late       []func()
	lateAt     []time.Time
	// fault, if set, picks what goes wrong with a call.
	fault func(command string) string
	// inCall runs while the api waits for the game, without any lock.
	inCall func(command string)
	lane   sync.Mutex
	// waiting calls of the engine at the moment, and the most there were.
	waiting, queued int

	started   map[string]int
	starts    int
	calls     map[string]int
	held      int // actions refused because of a hold
	decisions []site.Decision
}

// fakeAPI speaks as api/src/bridge/engine.ts does and has a game behind it.
type fakeAPI struct {
	t     testing.TB
	clock wallclock.Clock
	*httptest.Server

	mu     sync.Mutex
	pilots map[string]*fakePilot
	jobs   int
	// holdAll is the hold after the start of the api.
	holdAll time.Time
	down    bool
	settle  time.Duration
	padding string // makes the cargo as large as a real one
	planned int
	planFor func(p *fakePilot, w http.ResponseWriter) bool
}

func newFakeAPI(t testing.TB, clock wallclock.Clock) *fakeAPI {
	a := &fakeAPI{t: t, clock: clock, pilots: map[string]*fakePilot{}, settle: 90 * time.Second}
	a.Server = httptest.NewServer(a)
	t.Cleanup(a.Close)
	return a
}

func (a *fakeAPI) pilot(id string, want map[string]int, modules ...string) *fakePilot {
	p := &fakePilot{id: id, want: want, modules: modules, jobs: map[string]*fakeJob{}, cargo: map[string]int{}, started: map[string]int{}, calls: map[string]int{},
		row: Account{ID: id, Production: site.Production{State: site.StateRunning, Goal: "1"}}}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pilots[id] = p
	return p
}

// with runs f under the lock.
func (a *fakeAPI) with(f func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f()
}

func (a *fakeAPI) client() *Client {
	c, err := NewClient(a.URL, testSecret)
	if err != nil {
		a.t.Fatal(err)
	}
	return c
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, status int, code string, more ...any) {
	body := map[string]any{"error": code, "message": "x"}
	for i := 0; i+1 < len(more); i += 2 {
		body[more[i].(string)] = more[i+1]
	}
	answer(w, status, body)
}

func (a *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Engine-Secret") != testSecret || r.Header.Get("X-Forwarded-For") != "" {
		fail(w, 404, "not_found")
		return
	}
	a.mu.Lock()
	down := a.down
	a.mu.Unlock()
	if down {
		panic(http.ErrAbortHandler)
	}
	if r.URL.Path == "/bridge/engine/accounts" && r.Method == http.MethodGet {
		if r.URL.Query().Get("refine") != "1" {
			fail(w, 400, "no_refine")
			return
		}
		a.accounts(w)
		return
	}
	var body struct {
		AccountID string                     `json:"accountId"`
		Command   string                     `json:"command"`
		Arguments map[string]json.RawMessage `json:"arguments"`
		Cargo     json.RawMessage            `json:"cargo"`
		Industry  json.RawMessage            `json:"industry"`
		Decisions []site.Decision            `json:"decisions"`
	}
	data, _ := io.ReadAll(r.Body)
	if json.Unmarshal(data, &body) != nil {
		fail(w, 400, "bad_request")
		return
	}
	a.mu.Lock()
	p := a.pilots[body.AccountID]
	a.mu.Unlock()
	if p == nil {
		fail(w, 404, "not_found")
		return
	}
	switch r.URL.Path {
	case "/bridge/engine/call":
		a.with(func() { p.waiting++; p.queued = max(p.queued, p.waiting) })
		defer a.with(func() { p.waiting-- })
		p.lane.Lock()
		defer p.lane.Unlock()
		a.call(w, p, body.Command, body.Arguments)
	case "/bridge/engine/plan":
		if !bytes.Contains(data, []byte(`"refine":true`)) {
			fail(w, 400, "no_refine")
			return
		}
		a.plan(w, p, body.Cargo, body.Industry)
	case "/bridge/engine/decisions":
		a.with(func() { p.decisions = append(p.decisions, body.Decisions...) })
		answer(w, 200, map[string]any{"ok": true, "stored": len(body.Decisions), "skipped": 0})
	default:
		fail(w, 404, "not_found")
	}
}

func (a *fakeAPI) accounts(w http.ResponseWriter) {
	rows := []any{}
	a.mu.Lock()
	for _, p := range a.pilots {
		if p.hidden || p.row.State == site.StateIdle {
			continue
		}
		var goal any
		if p.row.Goal != "" {
			goal = p.row.Goal
		}
		excluded := p.row.Excluded
		if excluded == nil {
			excluded = []string{}
		}
		rows = append(rows, map[string]any{"accountId": p.id, "state": p.row.State, "excluded": excluded, "updatedAt": 1, "resume": p.row.Resume,
			"resumedAt": nil, "goal": goal, "pausedBy": nil, "pausedSource": nil, "waiting": []any{}, "holdStartsMs": p.holdStartsFor(a.clock.Now())})
	}
	a.mu.Unlock()
	answer(w, 200, map[string]any{"accounts": rows})
}

func isAction(command string) bool {
	return slices.Contains([]string{"start_job", "collect_output", "stack_all"}, command)
}

func (a *fakeAPI) call(w http.ResponseWriter, p *fakePilot, command string, args map[string]json.RawMessage) {
	a.mu.Lock()
	inCall := p.inCall
	a.mu.Unlock()
	if inCall != nil {
		inCall(command)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.clock.Now()
	p.calls[command]++
	a.catchUp(p, now)
	if p.row.State != site.StateRunning && (isAction(command) || p.row.State != site.StatePaused) {
		fail(w, 403, "not_running")
		return
	}
	if until := maxTime(p.holdTo, a.holdAll); isAction(command) && until.After(now) {
		p.held++
		fail(w, 409, "hold", "until", until.UnixMilli())
		return
	}
	if hold := p.holdStartsFor(now); hold > 0 && command == "start_job" {
		p.heldStarts++
		fail(w, 409, "hold", "until", p.holdStarts.UnixMilli(), "holdStartsMs", hold)
		return
	}
	if p.hidden {
		fail(w, 409, "bridge_offline")
		return
	}
	fault := ""
	if p.fault != nil {
		fault = p.fault(command)
	}
	var reply string
	if fault == "" || strings.HasSuffix(fault, "+") && fault != lateCall {
		reply = a.play(p, command, args, now)
	}
	kind := "ok"
	if strings.Contains(reply, "game_error") {
		kind = "game"
	}
	ok := func(kind, reason, reply string, more ...any) {
		body := map[string]any{"id": "x", "kind": kind, "reason": reason, "reply": json.RawMessage(reply)}
		for i := 0; i+1 < len(more); i += 2 {
			body[more[i].(string)] = more[i+1]
		}
		answer(w, 200, body)
	}
	lose := func() {
		settle := now.Add(a.settle)
		if isAction(command) {
			p.holdTo = settle
		}
		fail(w, 504, "outcome_unknown", "id", "x", "settleAt", settle.UnixMilli())
	}
	switch fault {
	case "":
		ok(kind, "", reply)
	case lostAnswer, lostCall:
		lose()
	case lateCall:
		p.late, p.lateAt = append(p.late, func() { a.play(p, command, args, now.Add(time.Minute)) }), append(p.lateAt, now.Add(time.Minute))
		lose()
	case pipeDone, pipeLost:
		p.holdTo = now.Add(time.Minute)
		ok("pipe", "no answer", `{}`, "settleAt", p.holdTo.UnixMilli())
	case cutDone, cutBefore:
		panic(http.ErrAbortHandler)
	case errorDone, errorBefore:
		fail(w, 500, "internal")
	case brokenJSON:
		w.WriteHeader(200)
		_, _ = io.WriteString(w, `{"kind":"ok","reply":`)
	case expired:
		ok("expired", "it came too late", `{}`)
	case queued:
		fail(w, 409, "expired")
	case offline:
		fail(w, 409, "bridge_offline")
	case notSentKind, notAllowed:
		ok(fault, "x", `{}`)
	case gameRefuses:
		ok("game", "offline", `{"code":"game_error","data":{"code":"game_error","detail":{"reason":"offline"}}}`)
	default:
		a.t.Errorf("no fault %q", fault)
	}
}

func (p *fakePilot) holdStartsFor(now time.Time) int64 {
	return max(0, p.holdStarts.Sub(now).Milliseconds())
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// catchUp executes the calls that were on their way.
func (a *fakeAPI) catchUp(p *fakePilot, now time.Time) {
	for len(p.late) > 0 && !p.lateAt[0].After(now) {
		f := p.late[0]
		p.late, p.lateAt = p.late[1:], p.lateAt[1:]
		f()
	}
}

func gameError(reason string) string {
	return fmt.Sprintf(`{"code":"game_error","data":{"code":"game_error","detail":{"reason":%q}}}`, reason)
}

func (a *fakeAPI) play(p *fakePilot, command string, args map[string]json.RawMessage, now time.Time) string {
	module := string(args["module_id"])
	switch command {
	case "list_industry":
		rows := []string{}
		for _, id := range p.modules {
			job := "null"
			if j := p.jobs[id]; j != nil {
				state, left := "ready", 0.0
				if j.end.After(now) {
					state, left = "running", j.end.Sub(now).Seconds()
				}
				job = fmt.Sprintf(`{"job_id":%d,"recipe":"R%s","recipe_id":%s,"state":%q,"runs":%d,"runs_done":0,"seconds_left":%f,"started_by_you":true}`, j.id, j.recipe, j.recipe, state, j.runs, left)
			}
			rows = append(rows, fmt.Sprintf(`{"module_id":%s,"name":"Printer","kind":"printer","online":true,"job":%s}`, id, job))
		}
		return `{"modules":[` + strings.Join(rows, ",") + `]}`
	case "list_cargo":
		rows := []string{}
		for id, n := range p.cargo {
			rows = append(rows, fmt.Sprintf(`{"type_id":%s,"quantity":%d}`, id, n))
		}
		return `{"items":[` + strings.Join(rows, ",") + `],"padding":"` + a.padding + `"}`
	case "list_recipes":
		id := string(args["recipe_id"])
		return fmt.Sprintf(`{"recipes":[{"recipe_id":%s,"name":"R%s","max_runs":5,"runs_covered":100,"run_seconds":10,"inputs_per_run":[]}]}`, id, id)
	case "start_job":
		if p.jobs[module] != nil {
			return gameError("busy")
		}
		var runs int
		_ = json.Unmarshal(args["runs"], &runs)
		recipe := string(args["recipe_id"])
		a.jobs++
		p.starts++
		p.started[recipe] += runs
		p.jobs[module] = &fakeJob{id: a.jobs, recipe: recipe, runs: runs, end: now.Add(time.Duration(runs) * 10 * time.Second)}
		return fmt.Sprintf(`{"job_id":%d,"runs":%d,"recipe":"R%s"}`, a.jobs, runs, recipe)
	case "collect_output":
		j := p.jobs[module]
		if j == nil || j.end.After(now) {
			return gameError("nothing_made")
		}
		p.cargo[j.recipe] += j.runs
		delete(p.jobs, module)
		return `{"items":[]}`
	case "stack_all":
		return `{"ok":true}`
	}
	a.t.Errorf("unexpected %s", command)
	return `{}`
}

// plan counts what is in the cargo and in the jobs, as the site does.
func (a *fakeAPI) plan(w http.ResponseWriter, p *fakePilot, cargo, industry json.RawMessage) {
	a.mu.Lock()
	planFor := a.planFor
	a.planned++
	a.mu.Unlock()
	if planFor != nil && planFor(p, w) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.row.State != site.StateRunning {
		fail(w, 409, "not_running")
		return
	}
	if p.row.Goal == "" {
		fail(w, 404, "no_draft")
		return
	}
	have := map[string]int{}
	var c struct {
		Items []struct {
			Type     json.Number `json:"type_id"`
			Quantity int
		}
	}
	var in struct {
		Modules []struct {
			ID   json.RawMessage `json:"module_id"`
			Name string
			Job  *struct {
				Recipe json.Number `json:"recipe_id"`
				Runs   int
			}
		}
	}
	if json.Unmarshal(cargo, &c) != nil || json.Unmarshal(industry, &in) != nil {
		fail(w, 400, "bad_request")
		return
	}
	for _, item := range c.Items {
		have[item.Type.String()] += item.Quantity
	}
	var modules []string
	for _, m := range in.Modules {
		if m.Job != nil {
			have[m.Job.Recipe.String()] += m.Job.Runs
		}
		if m.Name != "" {
			modules = append(modules, string(m.ID))
		}
	}
	rows := []any{}
	for _, recipe := range []string{"7", "8", "9"} {
		if need := p.want[recipe] - have[recipe]; need > 0 && len(modules) > 0 {
			rows = append(rows, map[string]any{"module": "Printer #" + modules[len(rows)%len(modules)], "item": "R" + recipe, "recipeId": json.Number(recipe), "runs": need})
		}
	}
	answer(w, 200, map[string]any{"summary": "x", "goal": p.row.Goal, "printOrder": rows, "missing": map[string]any{}, "blocked": []any{}, "remaining": []any{}, "holdStartsMs": p.holdStartsFor(a.clock.Now())})
}

// reached reports whether the pilot has all of the goal and nothing runs.
func (p *fakePilot) reached() bool {
	for recipe, n := range p.want {
		if p.cargo[recipe] < n {
			return false
		}
	}
	return len(p.jobs) == 0 && len(p.late) == 0
}

func (p *fakePilot) told(kind string) (n int) {
	for _, d := range p.decisions {
		if d.Kind == kind {
			n++
		}
	}
	return n
}

// logs keeps what the program has written.
type logs struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logs) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(b)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func (l *logs) logger() *slog.Logger { return slog.New(slog.NewTextHandler(l, nil)) }

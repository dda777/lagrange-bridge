package produce

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock/clocktest"
)

func running() *site.Production {
	return &site.Production{State: "running", Mode: "local", Goal: "g", Excluded: []string{"9"}, Resume: 2}
}

type rig struct {
	clock *clocktest.Clock
	gate  *Gate
	scope []string
	fail  error
}

func newRig(p *site.Production) *rig {
	r := &rig{clock: clocktest.New(), scope: []string{"bridge:read", "bridge:produce"}}
	r.gate = &Gate{Local: true, Engine: site.ModeLocal, Clock: r.clock, Scope: func() ([]string, error) { return r.scope, r.fail }}
	r.gate.CheckLink(0)
	r.gate.Heard(p)
	return r
}

func TestEveryLayerMustHold(t *testing.T) {
	const idle, paused, run = engine.StateIdle, engine.StatePaused, engine.StateRunning
	for name, c := range map[string]struct {
		change                func(r *rig)
		state                 string
		plans, start, collect bool
	}{
		"all hold":                {func(*rig) {}, run, true, true, true},
		"no local switch":         {func(r *rig) { r.gate.Local = false }, idle, false, false, false},
		"no right in the link":    {func(r *rig) { r.scope = r.scope[:1]; r.gate.CheckLink(0) }, idle, false, false, false},
		"link not readable":       {func(r *rig) { r.fail = errors.New("x"); r.gate.CheckLink(0) }, idle, false, false, false},
		"site silent since start": {func(r *rig) { r.gate.site = nil }, idle, false, false, false},
		"site says nothing of it": {func(r *rig) { r.gate.Heard(nil) }, idle, false, false, false},
		"site idle":               {func(r *rig) { r.gate.site.State = "idle" }, idle, false, false, false},
		"site in a new state":     {func(r *rig) { r.gate.site.State = "turbo" }, idle, false, false, false},
		"site paused":             {func(r *rig) { r.gate.site.State = "paused" }, paused, false, false, false},
		"engine on the site":      {func(r *rig) { r.gate.site.Mode = "server" }, idle, false, false, false},
		"mode unknown":            {func(r *rig) { r.gate.site.Mode = "" }, idle, false, false, false},
		"saved state damaged":     {func(r *rig) { r.gate.Broken = "x" }, idle, false, false, false},
		"scope denied":            {func(r *rig) { r.gate.deny() }, paused, false, false, false},
		"plan refused":            {func(r *rig) { r.gate.Halt() }, paused, false, false, false},
		"no goal":                 {func(r *rig) { r.gate.site.Goal = "" }, run, false, false, true},
		"site silent for 2 min":   {func(r *rig) { r.clock.Advance(SiteSilence) }, run, false, false, true},
		"site silent for less":    {func(r *rig) { r.clock.Advance(SiteSilence - time.Second) }, run, true, true, true},
		"paused, then silent": {func(r *rig) {
			r.gate.site.State = "paused"
			r.clock.Advance(time.Hour)
		}, paused, false, false, false},
	} {
		r := newRig(running())
		c.change(r)
		control := r.gate.Control()
		if control.State != c.state || (control.Goal != "") != c.plans {
			t.Errorf("%s: %+v", name, control)
		}
		if (r.gate.may("start_job", "7") == nil) != c.start || (r.gate.may("collect_output", "7") == nil) != c.collect || (r.gate.may("stack_all", "") == nil) != c.start {
			t.Errorf("%s: %v", name, r.gate.may("start_job", "7"))
		}
		if err := r.gate.may("start_job", "7"); err != nil && !errors.Is(err, allow.ErrProduceOff) {
			t.Errorf("%s: %v", name, err)
		}
		if status := r.gate.status(); (status.Engine == "producing") != c.start {
			t.Errorf("%s: %+v", name, status)
		}
	}
	c := newRig(running()).gate.Control()
	if !reflect.DeepEqual(c.Excluded, map[string]bool{"9": true}) || c.Resume != 2 || c.Goal != "g" {
		t.Errorf("%+v", c)
	}
}

func TestDeniedScopeEndsWithContinue(t *testing.T) {
	for name, c := range map[string]struct {
		next []*site.Production
		on   bool
	}{
		"nothing new":  {[]*site.Production{running()}, false},
		"continue":     {[]*site.Production{{State: "running", Mode: "local", Goal: "g", Resume: 3}}, true},
		"started anew": {[]*site.Production{{State: "idle", Mode: "local", Goal: "g", Resume: 2}, running()}, true},
	} {
		r := newRig(running())
		r.gate.deny()
		for _, p := range c.next {
			r.gate.Heard(p)
		}
		if (r.gate.may("start_job", "7") == nil) != c.on {
			t.Errorf("%s: %+v", name, r.gate.verdict())
		}
	}
}

func TestOnlyLimitsTheModules(t *testing.T) {
	r := newRig(running())
	r.gate.Only = []string{"7", "8"}
	r.gate.Heard(nil)
	if got := r.gate.Control().Only; !slices.Equal(got, r.gate.Only) {
		t.Errorf("the engine is told %q", got)
	}
	r.gate.Heard(running())
	for id, ok := range map[string]bool{"7": true, "8": true, "5": false, "": true} {
		for _, command := range []string{"start_job", "collect_output"} {
			if (r.gate.may(command, id) == nil) != ok {
				t.Errorf("%s %q", command, id)
			}
		}
	}
	for in, want := range map[string][]string{"": nil, "7": {"7"}, "7, 8": {"7", "8"}} {
		if got, err := ParseOnly(in); err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{",", "7,", "x", "7;8", "-1"} {
		if _, err := ParseOnly(in); err == nil {
			t.Errorf("%q was taken", in)
		}
	}
}

func TestServeCallsOfTheSite(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		change     func(r *rig)
		read, make bool
	}{
		"runs on the site":     {func(*rig) {}, true, true},
		"not heard of yet":     {func(r *rig) { r.gate.site = nil }, true, false},
		"paused":               {func(r *rig) { r.gate.site.State = "paused" }, true, false},
		"engine here":          {func(r *rig) { r.gate.Engine = site.ModeLocal }, false, false},
		"site in local mode":   {func(r *rig) { r.gate.site.Mode = "local" }, true, false},
		"off here":             {func(r *rig) { r.gate.Local = false }, false, false},
		"no right in the link": {func(r *rig) { r.scope = nil; r.gate.CheckLink(0) }, false, false},
		"scope denied":         {func(r *rig) { r.gate.deny() }, true, false},
		"site silent":          {func(r *rig) { r.clock.Advance(SiteSilence) }, true, false},
	} {
		p := running()
		p.Mode = site.ModeServer
		r := newRig(p)
		r.gate.Engine = site.ModeServer
		c.change(r)
		if got := r.gate.Serve(ctx, "list_industry", nil) == nil; got != c.read {
			t.Errorf("%s: read %v", name, got)
		}
		for _, command := range []string{"start_job", "collect_output", "stack_all"} {
			if got := r.gate.Serve(ctx, command, nil) == nil; got != c.make {
				t.Errorf("%s: %s %v", name, command, got)
			}
		}
	}
}

// A click of the pilot on the site: only what he set on this computer counts.
func TestServeAClickOfThePilot(t *testing.T) {
	ctx := gp.WithSource(context.Background(), gp.SourcePilot)
	args := map[string]json.RawMessage{"module_id": json.RawMessage(`7`)}
	for name, c := range map[string]struct {
		change func(r *rig)
		ok     bool
	}{
		"runs":                    {func(*rig) {}, true},
		"idle":                    {func(r *rig) { r.gate.site.State = "idle" }, true},
		"paused":                  {func(r *rig) { r.gate.site.State = "paused" }, true},
		"not heard of yet":        {func(r *rig) { r.gate.site = nil }, true},
		"the other mode":          {func(r *rig) { r.gate.site.Mode = "other" }, true},
		"starts are held":         {func(r *rig) { r.gate.HoldStarts(time.Hour) }, true},
		"a change is announced":   {func(r *rig) { r.gate.Stale = func() bool { return true } }, true},
		"excluded for the engine": {func(r *rig) { r.gate.site.Excluded = []string{"7"} }, true},
		"among --only":            {func(r *rig) { r.gate.Only = []string{"7"} }, true},
		"not among --only":        {func(r *rig) { r.gate.Only = []string{"8"} }, false},
		"off here":                {func(r *rig) { r.gate.Local = false }, false},
		"no right in the link":    {func(r *rig) { r.scope = r.scope[:1] }, false},
		"saved state damaged":     {func(r *rig) { r.gate.Broken = "x" }, false},
	} {
		for _, engine := range []string{site.ModeServer, site.ModeLocal} {
			r := newRig(running())
			r.gate.Engine = engine
			c.change(r)
			g := &game{reply: `{"ok":true}`}
			caller := &Caller{Game: g, Gate: r.gate, Clock: r.clock}
			_, err := caller.Call(ctx, "collect_output", args)
			if served := r.gate.Serve(ctx, "collect_output", args) == nil; served != c.ok || (err == nil) != c.ok || (len(g.calls) == 1) != c.ok {
				t.Errorf("%s, engine %s: served %v, called %q, %v", name, engine, served, g.calls, err)
			}
			for _, command := range []string{"start_job", "stack_all", "pause_job", "resume_job", "list_industry", "jettison"} {
				if err := r.gate.Serve(ctx, command, args); gp.Kind(gp.Reply{}, err) != gp.NotSent {
					t.Errorf("%s: %s %v", name, command, err)
				}
			}
			if r.gate.Serve(ctx, "collect_output", nil) == nil {
				t.Errorf("%s: without a module", name)
			}
		}
	}
}

type game struct {
	reply string
	err   error
	calls []string
}

func (g *game) Call(_ context.Context, command string, _ map[string]json.RawMessage) (gp.Reply, error) {
	g.calls = append(g.calls, command)
	return gp.Reply{Raw: json.RawMessage(g.reply)}, g.err
}

func TestCallerChecksRightBeforeTheAction(t *testing.T) {
	r := newRig(running())
	g := &game{reply: `{"job_id":1}`}
	c := &Caller{Game: g, Gate: r.gate, Clock: r.clock}
	args := map[string]json.RawMessage{"module_id": json.RawMessage(`7`)}
	if _, err := c.Call(context.Background(), "start_job", args); err != nil || r.gate.status().Pairing != "ok" {
		t.Error(err)
	}
	// The pilot linked again without production a moment ago.
	r.scope = r.scope[:1]
	reply, err := c.Call(context.Background(), "start_job", args)
	if gp.Kind(reply, err) != gp.NotSent || len(g.calls) != 1 {
		t.Error(err, g.calls)
	}
	if _, err := c.Call(context.Background(), "list_industry", nil); err != nil || c.reading == nil || c.silent {
		t.Error("a reading was not taken")
	}
	r.scope = append(r.scope, "bridge:produce")
	g.reply = `{"code":"scope_denied"}`
	_, _ = c.Call(context.Background(), "stack_all", nil)
	if _, err := c.Call(context.Background(), "start_job", args); gp.Kind(gp.Reply{}, err) != gp.NotSent || len(g.calls) != 3 || !strings.HasPrefix(r.gate.status().Pairing, "refused") {
		t.Error(err, g.calls)
	}
}

func TestPlanner(t *testing.T) {
	ctx := context.Background()
	golden, err := os.ReadFile("../engine/testdata/engine-plan.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(running())
	asked := 0
	var reply json.RawMessage
	var fail error
	p := &Planner{Gate: r.gate, Ask: func(_ context.Context, cargo, industry json.RawMessage) (json.RawMessage, error) {
		asked++
		if string(cargo) != `{"c":1}` || string(industry) != `{"i":1}` {
			t.Errorf("%s %s", cargo, industry)
		}
		return reply, fail
	}}
	plan := func() (engine.Plan, error) {
		return p.Plan(ctx, json.RawMessage(`{"c":1}`), json.RawMessage(`{"i":1}`))
	}

	reply = golden
	// The goal of the plan is newer than the last word of the site.
	if got, err := plan(); err != nil || len(got.Steps) != 4 || r.gate.Control().Goal != "1700000000000" {
		t.Errorf("%+v %v", got, err)
	}
	fail = &site.APIError{Status: 503}
	if _, err := plan(); err == nil || r.gate.Control().Goal == "" {
		t.Error("an error of the site is not an answer", err)
	}
	fail = &site.APIError{Status: 409, Code: "not_running"}
	before := asked
	for range 3 {
		if _, err := plan(); err == nil {
			t.Error("a plan although nothing runs")
		}
	}
	if asked != before+1 || r.gate.Control().State != engine.StatePaused {
		t.Errorf("asked %d times", asked-before)
	}
	if !r.gate.Heard(running()) || r.gate.Control().State != engine.StateRunning {
		t.Error("the site's next word does not count")
	}
	fail = &site.APIError{Status: 404, Code: "no_draft"}
	if got, err := plan(); err != nil || !got.Incomplete || len(got.Steps) != 0 || r.gate.Control().Goal != "" {
		t.Errorf("%+v %v", got, err)
	}
	r.gate.Heard(running())
	fail = &site.APIError{Status: 404, Code: "not_found"}
	if _, err := plan(); err == nil || r.gate.Control().Goal == "" {
		t.Error("a site without the route is not an empty planner")
	}
}

func TestFeed(t *testing.T) {
	clock := clocktest.New()
	var batches [][]site.Decision
	var fail error
	var notes []string
	f := &Feed{Clock: clock, Note: func(s string) { notes = append(notes, s) }, Post: func(_ context.Context, d []site.Decision) (int, error) {
		batches = append(batches, d)
		return 0, fail
	}}
	flush := func() { f.Flush(context.Background()) }
	flush()
	f.Add(engine.Decision{Kind: "started", ModuleID: "7", RecipeID: "349", Recipe: strings.Repeat("я", 300), Runs: 2, Text: strings.Repeat("ю", 300)})
	f.Add(engine.Decision{Kind: "waiting_pilot", Reason: "away", ModuleID: "x", RecipeID: "x", Runs: -1, Text: "a"})
	flush()
	if len(batches) != 1 || len(batches[0]) != 2 {
		t.Fatalf("%+v", batches)
	}
	d := batches[0][0]
	if d.At != clock.Now().UnixMilli() || d.ModuleID != "7" || d.RecipeID != "349" || d.Runs != 2 || len([]rune(d.Text)) != 200 || len([]rune(d.Recipe)) != 200 {
		t.Errorf("%+v", d)
	}
	if d := batches[0][1]; d.ModuleID != "" || d.RecipeID != "" || d.Reason != "away" || d.Runs != 0 {
		t.Errorf("%+v", d)
	}

	for i := range 260 {
		f.Add(engine.Decision{Kind: "started", Text: fmt.Sprint(i)})
	}
	flush()
	if len(batches) != 1 {
		t.Error("two posts within 10 s")
	}
	clock.Advance(flushEvery)
	fail = &site.NetworkError{Err: errors.New("x")}
	flush()
	fail = nil
	clock.Advance(flushEvery)
	flush()
	if a, b := batches[1], batches[2]; len(a) != 50 || a[0].Text != "60" || !reflect.DeepEqual(a, b) {
		t.Errorf("the oldest are dropped, a lost batch is sent again: %q %q", a[0].Text, b[0].Text)
	}
	clock.Advance(flushEvery)
	fail = &site.APIError{Status: 429}
	flush()
	clock.Advance(flushEvery)
	flush()
	if len(batches) != 4 {
		t.Error("asked again within a minute after 429")
	}
	clock.Advance(busyFor)
	fail = &site.APIError{Status: 403}
	flush()
	fail = nil
	clock.Advance(flushEvery)
	flush()
	if last := batches[len(batches)-1]; last[0].Text != "160" {
		t.Errorf("a batch the site will never take blocks the rest: %q", last[0].Text)
	}
	if len(notes) != 263 || f.last.Text != "259" {
		t.Error(len(notes), f.last)
	}
}

func TestStateFile(t *testing.T) {
	dir := t.TempDir()
	f := NewStateFile(dir)
	if s, err := f.Load(); err != nil || s.Version != 0 {
		t.Error(s, err)
	}
	at := time.Unix(1_700_000_000, 0).UTC()
	want := engine.State{Version: engine.StateVersion, Own: map[string]string{"7": "5"}, Acted: at, Goal: "g", Resume: 3,
		Unconfirmed: map[string][]engine.Attempt{"7": {{RecipeID: "1", Runs: 2, At: at, Lost: true}}},
		Jobs:        map[string]engine.KnownJob{"7": {JobID: "5", Entry: json.RawMessage(`{"module_id":7}`), Due: at}},
		Others:      map[string]engine.KnownJob{"8": {JobID: "6", Entry: json.RawMessage(`{"module_id":8}`), Due: at}},
		Ships:       [][]string{{"7", "8"}, {"9"}}}
	if err := f.Save(want); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Load(); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v %v", got, err)
	}
	path := filepath.Join(dir, "engine.json")
	// A field of a later version does not make the file unreadable.
	os.WriteFile(path, []byte(fmt.Sprintf(`{"Version":%d,"Later":{}}`, engine.StateVersion)), 0o600)
	if _, err := f.Load(); err != nil {
		t.Error(err)
	}
	for _, damaged := range []string{"", "{", "{}", "[]", `{"Version":99}`} {
		os.WriteFile(path, []byte(damaged), 0o600)
		if _, err := f.Load(); err == nil || !strings.Contains(err.Error(), "delete "+path) {
			t.Errorf("%q: %v", damaged, err)
		}
	}
	if NewStateFile(filepath.Join(path, "x")).Save(want) == nil {
		t.Error("a failed write went unnoticed")
	}
}

func TestControllerIDIsStable(t *testing.T) {
	dir := t.TempDir()
	first, err := ControllerID(dir)
	again, _ := ControllerID(dir)
	other, _ := ControllerID(t.TempDir())
	if err != nil || first != again || first == other || !controllerForm.MatchString(first) {
		t.Error(first, again, other, err)
	}
}

func TestWriter(t *testing.T) {
	ctx := context.Background()
	var asked []string
	var reply string
	var fail error
	w := &Writer{ID: "lagrange-bridge-0", Control: func(_ context.Context, subcommand, id string) (gp.Reply, error) {
		asked = append(asked, subcommand+" "+id)
		return gp.Reply{Raw: json.RawMessage(reply)}, fail
	}}
	reply = `{"draining":false,"required":true,"writer":null}`
	if s, err := w.Status(ctx); err != nil || !s.Required || s.Draining {
		t.Error(s, err)
	}
	for _, reply = range []string{`{}`, `{"required":false}`, `{"required":"no","draining":false}`, `{"code":"pipe_error"}`} {
		if _, err := w.Status(ctx); err == nil {
			t.Errorf("%s was taken for a status", reply)
		}
	}
	reply = `{"data":{"code":"game_error","detail":{"reason":"held"}}}`
	if err := w.Claim(ctx); !errors.Is(err, engine.ErrWriterBusy) || w.held {
		t.Error(err)
	}
	reply, fail = ``, gp.ErrTimeout
	if err := w.Claim(ctx); err == nil || errors.Is(err, engine.ErrWriterBusy) {
		t.Error("the claim may be held:", err)
	}
	reply, fail = `{}`, nil
	if err := w.Claim(ctx); err != nil || !w.held || w.carry(ctx) == ctx {
		t.Error(err)
	}
	if err := w.Release(ctx); err != nil || w.held || w.carry(ctx) != ctx {
		t.Error(err)
	}
	if asked[0] != "status lagrange-bridge-0" || asked[len(asked)-1] != "release lagrange-bridge-0" {
		t.Errorf("%q", asked)
	}
}

func TestStopsAreToldOnce(t *testing.T) {
	r := newRig(running())
	var notes []string
	u := &Unit{Gate: r.gate, Feed: &Feed{Clock: r.clock, Note: func(s string) { notes = append(notes, s) }}}
	report := func() { u.Report(); u.Report() }
	report()
	r.clock.Advance(SiteSilence)
	report()
	r.gate.Heard(running())
	report()
	server := running()
	server.Mode = "server"
	r.gate.Heard(server)
	report()
	r.gate.Heard(&site.Production{State: "idle", Mode: "server"})
	report()
	want := []string{"no_plan, the site has not answered", "goes on", "errors, the site is set to run the engine itself"}
	if len(notes) != len(want) {
		t.Fatalf("%q", notes)
	}
	for i := range want {
		if !strings.HasPrefix(notes[i], want[i]) {
			t.Errorf("%q", notes[i])
		}
	}
	if len(u.Feed.queue) != 2 || u.Status().Last == nil {
		t.Errorf("%+v", u.Feed.queue)
	}
}

func TestOnlyRefusesStacking(t *testing.T) {
	r := newRig(running())
	r.gate.Only = []string{"7"}
	if err := r.gate.may("stack_all", ""); !errors.Is(err, allow.ErrProduceOff) {
		t.Errorf("%v", err)
	}
	r.gate.Engine, r.gate.site.Mode = site.ModeServer, site.ModeServer
	if r.gate.Serve(context.Background(), "stack_all", nil) == nil {
		t.Error("the site may stack")
	}
	if err := r.gate.Serve(context.Background(), "start_job", nil); err != nil {
		t.Error(err) // Which module is checked with the call itself.
	}
}

func TestAPollHoldsTheEngine(t *testing.T) {
	r := newRig(running())
	r.gate.Stale = func() bool { return true }
	if c := r.gate.Control(); c.State == engine.StateRunning || r.gate.may("start_job", "7") == nil || r.gate.may("collect_output", "7") == nil {
		t.Errorf("%+v", c)
	}
	r.clock.Advance(SiteSilence)
	if c := r.gate.Control(); c.State != engine.StateRunning || r.gate.may("collect_output", "7") != nil || r.gate.may("start_job", "7") == nil {
		t.Errorf("the rule for a silent site: %+v", c)
	}
}

func TestSlowKeyring(t *testing.T) {
	r := newRig(running())
	took := 11 * time.Second
	r.gate.Scope = func() ([]string, error) {
		r.clock.Advance(took)
		return r.scope, nil
	}
	if err := r.gate.may("start_job", "7"); !errors.Is(err, allow.ErrProduceOff) {
		t.Errorf("%v", err)
	}
	took = 0
	if r.gate.may("start_job", "7") == nil {
		t.Error("the decision was taken before the wait")
	}
	r.gate.fresh()
	if err := r.gate.may("start_job", "7"); err != nil {
		t.Error(err)
	}
}

func TestStatusTellsWhyTheSiteStopped(t *testing.T) {
	for source, want := range map[string]string{
		"agent": "an agent", "link": "a link", "quarantine": "less than a day", "": "the plan was changed",
	} {
		p := running()
		p.State, p.PausedBy, p.PausedSource = "paused", "goal", source
		if got := newRig(p).gate.status().Engine; !strings.Contains(got, "paused: ") || !strings.Contains(got, want) {
			t.Errorf("%q: %s", source, got)
		}
	}
	p := running()
	p.Waiting = []site.Waiting{{Reason: "budget", Recipe: "Capacitor"}, {Reason: "away"}, {Reason: "other"}}
	want := []string{"waiting for you: budget for Capacitor", "waiting for you: another ship", "waiting for you"}
	if got := newRig(p).gate.status().Waiting; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

func TestARefusedDecisionDoesNotTakeTheOthers(t *testing.T) {
	clock := clocktest.New()
	var sent, notes []string
	var limited bool
	f := &Feed{Clock: clock, Note: func(s string) { notes = append(notes, s) }, Post: func(_ context.Context, d []site.Decision) (int, error) {
		if limited {
			return 0, &site.APIError{Status: 429}
		}
		if slices.ContainsFunc(d, func(x site.Decision) bool { return x.Text == "bad" }) {
			return 0, &site.APIError{Status: 400}
		}
		for _, x := range d {
			sent = append(sent, x.Text)
		}
		limited = len(sent) == 1
		return 0, nil
	}}
	for _, text := range []string{"a", "bad", "waiting"} {
		f.Add(engine.Decision{Kind: "waiting_pilot", Text: text})
	}
	notes = nil
	for range 6 {
		f.Flush(context.Background())
		limited = false
		clock.Advance(busyFor)
	}
	if !slices.Equal(sent, []string{"a", "waiting"}) || len(f.queue) != 0 {
		t.Errorf("%q, %d left", sent, len(f.queue))
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "refused") || !strings.Contains(notes[0], "bad") {
		t.Errorf("%q", notes)
	}
}

func TestSkippedDecisionsAreNoted(t *testing.T) {
	var notes []string
	f := &Feed{Clock: clocktest.New(), Note: func(s string) { notes = append(notes, s) }, Post: func(context.Context, []site.Decision) (int, error) { return 2, nil }}
	f.Add(engine.Decision{Kind: "started", Text: "a"})
	f.Flush(context.Background())
	if len(f.queue) != 0 || !strings.Contains(notes[len(notes)-1], "skipped 2") {
		t.Errorf("%q", notes)
	}
}

// The site drops a waiting_pilot decided before the pilot's last "continue", so
// it is told what the engine had seen, 0 included.
func TestAWaitingPilotCarriesResume(t *testing.T) {
	var sent []site.Decision
	f := &Feed{Clock: clocktest.New(), Note: func(string) {}, Post: func(_ context.Context, d []site.Decision) (int, error) {
		sent = append(sent, d...)
		return 0, nil
	}}
	f.Add(engine.Decision{Kind: engine.WaitingPilot, Reason: engine.ReasonAway, Text: "a"})
	f.Add(engine.Decision{Kind: engine.WaitingPilot, Reason: engine.ReasonBudget, Recipe: "R", Resume: 3, Text: "b"})
	f.Add(engine.Decision{Kind: engine.WaitingOver, Reason: engine.ReasonBudget, Recipe: "R", Resume: 4, Text: "c"})
	f.Flush(context.Background())
	got, _ := json.Marshal(sent)
	for _, want := range []string{`"resume":0,"text":"a"`, `"resume":3,"text":"b"`, `"kind":"waiting_over","recipe":"R","reason":"budget","text":"c"`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
}

// The site says for how long jobs may not be started. Whoever asks for them, in
// whatever place the engine runs, only starts are refused.
func TestAHoldOfTheSite(t *testing.T) {
	for _, mode := range []string{site.ModeLocal, site.ModeServer} {
		held := running()
		held.Mode, held.HoldStartsMs = mode, 180_000
		free := running()
		free.Mode = mode
		r := newRig(nil)
		r.gate.Engine = mode
		if r.gate.may("start_job", "7") == nil {
			t.Error("a start before the site has said anything")
		}
		r.gate.Heard(held)
		check := func(when string, start bool) {
			t.Helper()
			c := r.gate.Control()
			if (r.gate.may("start_job", "7") == nil) != start || (c.Goal != "") != start || c.State != engine.StateRunning {
				t.Errorf("%s, %s: %+v", mode, when, c)
			}
			for _, command := range []string{"collect_output", "stack_all"} {
				if err := r.gate.may(command, ""); err != nil {
					t.Errorf("%s, %s: %v", mode, when, err)
				}
			}
			if text := r.gate.status().Engine; strings.Contains(text, "no new jobs for") == start {
				t.Errorf("%s, %s: %s", mode, when, text)
			}
		}
		check("held", false)
		r.clock.Advance(100 * time.Second)
		// A reply that no longer names the hold does not shorten it.
		r.gate.Heard(free)
		r.gate.HoldStarts(time.Second)
		check("after 100 s", false)
		if text := r.gate.status().Engine; !strings.HasPrefix(text, "collecting only: no new jobs for 80 s: ") {
			t.Error(text)
		}
		// The next one is longer.
		r.gate.HoldStarts(90 * time.Second)
		r.clock.Advance(80 * time.Second)
		r.gate.Heard(free)
		check("after 180 s", false)
		r.clock.Advance(10 * time.Second)
		check("over", true)
	}
}

func TestAHoldGoesByTheMonotonicClock(t *testing.T) {
	for _, jump := range []time.Duration{24 * time.Hour, -24 * time.Hour} {
		clock := clocktest.NewSystemLike()
		g := &Gate{Clock: clock}
		g.HoldStarts(3 * time.Minute)
		clock.JumpWall(jump)
		if left := g.holding(); left != 3*time.Minute {
			t.Errorf("%v: %v left", jump, left)
		}
		clock.Advance(3 * time.Minute)
		if left := g.holding(); left != 0 {
			t.Errorf("%v: %v left at the end", jump, left)
		}
	}
}

// The engine looks at the excluded modules too, but its list may be a few seconds
// old, and a call of the site may have waited.
func TestAnExcludedModuleIsRefusedRightBeforeTheAction(t *testing.T) {
	for _, mode := range []string{site.ModeLocal, site.ModeServer} {
		p := running() // It excludes module 9.
		p.Mode = mode
		r := newRig(p)
		r.gate.Engine = mode
		g := &game{reply: `{}`}
		c := &Caller{Game: g, Gate: r.gate, Clock: r.clock}
		for _, command := range []string{"start_job", "collect_output", "pause_job", "resume_job"} {
			if _, err := c.Call(context.Background(), command, map[string]json.RawMessage{"module_id": json.RawMessage(`"9"`)}); !errors.Is(err, allow.ErrProduceOff) || len(g.calls) != 0 {
				t.Errorf("%s, %s: %v %q", mode, command, err, g.calls)
			}
		}
		if _, err := c.Call(context.Background(), "start_job", map[string]json.RawMessage{"module_id": json.RawMessage(`7`)}); err != nil {
			t.Error(err)
		}
	}
}

// The lines shown here say what the site shows; what is sent is as before.
func TestTheLinesNameTheProductAndNothingStuckThatIsNot(t *testing.T) {
	var notes []string
	f := &Feed{Clock: clocktest.New(), Note: func(s string) { notes = append(notes, s) }}
	f.Add(engine.Decision{Kind: engine.Started, Recipe: "Antenna", RecipeID: "349", Product: "Transmitter", Runs: 1, Text: "started"})
	f.Add(engine.Decision{Kind: engine.Stuck, Reason: engine.ReasonExcluded, Recipe: "Lens", Runs: 1, Text: "a finished job waits"})
	f.Add(engine.Decision{Kind: engine.Stuck, Recipe: "Lens", Runs: 1, Text: "the job is paused"})
	want := []string{"started, Transmitter x1: started", "waiting, Lens x1: a finished job waits", "stuck, Lens x1: the job is paused"}
	if !slices.Equal(notes, want) {
		t.Errorf("%q", notes)
	}
	if d := f.queue[0]; d.Recipe != "Antenna" || d.RecipeID != "349" {
		t.Errorf("%+v", d)
	}
	if d := f.queue[1]; d.Kind != "stuck" || d.Reason != "excluded" {
		t.Errorf("%+v", d)
	}
}

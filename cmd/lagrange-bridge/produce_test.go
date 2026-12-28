package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/auth"
	"github.com/dda777/lagrange-bridge/internal/bridge"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/journal"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

// fakeAction is the part of the fake ghostprotocol that acts. The job it runs is
// a file, as each call is a process of its own; the job is ready at once.
func fakeAction(command string, args map[string]json.RawMessage) (reply string, ok bool) {
	file := os.Getenv("CMD_GP_JOB")
	if file == "" {
		return "", false
	}
	if fault := os.Getenv("CMD_GP_FAULT"); fault != "" && command == "collect_output" {
		return fault, true
	}
	_, err := os.Stat(file)
	busy := err == nil
	switch command {
	case "list_industry":
		job := "null"
		if busy {
			job = `{"job_id":5,"recipe":"Capacitor","recipe_id":129,"state":"ready","runs":1,"seconds_left":0,"started_by_you":true,"makes":[]}`
		}
		return `{"modules":[{"module_id":700000000002,"name":"Emergency Printer","kind":"printer","online":true,"job":` + job + `}]}`, true
	case "list_recipes":
		return `{"recipes":[{"recipe_id":129,"name":"Capacitor","max_runs":5,"runs_covered":5,"run_seconds":1,"outputs_per_run":[],"inputs_per_run":[]}]}`, true
	case "start_job":
		os.WriteFile(file, nil, 0o600)
		return `{"job_id":5,"runs":1}`, true
	case "collect_output":
		os.Remove(file)
		return `{"ok":true}`, true
	case "stack_all":
		return `{"ok":true}`, true
	}
	return "", false
}

// producing points the program at a fake site on which production runs.
type producing struct {
	mu        sync.Mutex
	paths     []string
	decisions []string
	results   []string
	planned   bool
	done      func()
	// afterState ends the run a second after the first snapshot.
	afterState bool
}

func newProducing(t *testing.T, mode string, scope []string, stream http.HandlerFunc) *producing {
	t.Helper()
	p := &producing{}
	store := environment(t, func(w http.ResponseWriter, r *http.Request) {
		body := string(unpacked(t, r))
		p.mu.Lock()
		defer p.mu.Unlock()
		p.paths = append(p.paths, r.URL.Path)
		switch {
		case r.URL.Path == "/bridge/state":
			if p.afterState {
				time.AfterFunc(time.Second, p.done)
			}
			fmt.Fprintf(w, `{"ok":true,"pollMs":15000,"production":{"state":"running","mode":%q,"excluded":[],"resume":0,"goal":"17","holdStartsMs":0}}`, mode)
		case r.URL.Path == "/bridge/plan":
			if !strings.Contains(body, `"item_id"`) || !strings.Contains(body, `"industry":{"modules"`) {
				t.Errorf("plan request %.200s", body)
			}
			if p.planned {
				io.WriteString(w, `{"summary":"Nothing left to make","remaining":[],"printOrder":[],"goal":"17"}`)
				return
			}
			p.planned = true
			io.WriteString(w, `{"summary":"One job","remaining":[{"item":"Capacitor"}],"printOrder":[{"module":"Emergency Printer #700000000002","item":"Capacitor","recipeId":129,"runs":1,"itemIds":[720000000012]}],"goal":"17"}`)
		case r.URL.Path == "/bridge/decisions":
			var in struct{ Decisions []struct{ Kind string } }
			json.Unmarshal([]byte(body), &in)
			for _, d := range in.Decisions {
				p.decisions = append(p.decisions, d.Kind)
			}
			io.WriteString(w, `{"ok":true}`)
			if slices.Contains(p.decisions, "started") && slices.Contains(p.decisions, "collected") {
				p.done()
			}
		case strings.HasPrefix(r.URL.Path, "/bridge/calls/"):
			p.results = append(p.results, body)
			io.WriteString(w, `{"ok":true}`)
			p.done()
		case r.URL.Path == "/bridge/stream":
			p.mu.Unlock()
			stream(w, r)
			p.mu.Lock()
		}
	})
	if err := store.Save(auth.Tokens{Access: "lgo_a", Refresh: "lgor_a", IssuedAt: time.Now(), ExpiresIn: time.Hour, Issuer: os.Getenv("LAGRANGE_API"), Scope: scope}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CMD_GP", "1")
	t.Setenv("CMD_GP_JOB", filepath.Join(t.TempDir(), "job"))
	t.Setenv("LAGRANGE_GP", os.Args[0])
	return p
}

// run runs the program until the fake site has seen enough, or for limit.
func (p *producing) run(t *testing.T, limit time.Duration, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	p.done = cancel
	var out, errOut strings.Builder
	if code := run(ctx, append([]string{"run"}, args...), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	return out.String()
}

func quiet(w http.ResponseWriter, r *http.Request) {
	w.(http.Flusher).Flush()
	<-r.Context().Done()
}

// acted gives the commands of the journal that change the game.
func acted(t *testing.T) (commands []string) {
	t.Helper()
	lines, err := journal.Tail(os.Getenv("LAGRANGE_BRIDGE_HOME"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range lines {
		var e journal.Entry
		json.Unmarshal([]byte(line), &e)
		if slices.Contains([]string{"start_job", "collect_output", "stack_all"}, e.Command) && !e.Refused {
			commands = append(commands, e.Command)
		}
	}
	return commands
}

var mayProduce = []string{"bridge:read", "bridge:produce"}

// hasty is a clock that runs faster than the computer's.
type hasty struct{ begun time.Time }

const haste = 15

func (h hasty) Now() time.Time { return h.begun.Add(haste * time.Since(h.begun)).Round(0) }

func (h hasty) NewTimer(d time.Duration) wallclock.Timer {
	return wallclock.System{}.NewTimer(d / haste)
}

// The whole way: the engine stacks, starts and collects 15 s apart, which the
// clock makes one.
func TestRunProducesWithTheEngineHere(t *testing.T) {
	clock = hasty{time.Now()}
	t.Cleanup(func() { clock = wallclock.System{} })
	p := newProducing(t, "local", mayProduce, quiet)
	out := p.run(t, 60*time.Second, "--produce", "--engine", "local")
	if got := acted(t); !slices.Equal(got, []string{"stack_all", "start_job", "collect_output"}) {
		t.Errorf("%q\n%s", got, out)
	}
	if !slices.Contains(p.decisions, "started") || !slices.Contains(p.decisions, "collected") {
		t.Errorf("%q", p.decisions)
	}
	if !strings.Contains(out, "production: started, Capacitor x1: started") {
		t.Error(out)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("LAGRANGE_BRIDGE_HOME"), "engine.json")); err != nil {
		t.Error(err)
	}
}

func TestRunServesTheSite(t *testing.T) {
	call := func(w http.ResponseWriter, r *http.Request) {
		// The first snapshot tells the bridge that production runs.
		time.Sleep(time.Second)
		now := time.Now().UnixMilli()
		fmt.Fprintf(w, "event: hello\ndata: {\"pollMs\":15000,\"serverTime\":%d}\n\n", now)
		fmt.Fprintf(w, "event: call\nid: AAAAAAAAAAAAAAAAAAAAAA\ndata: {\"id\":\"AAAAAAAAAAAAAAAAAAAAAA\",\"command\":\"start_job\",\"arguments\":{\"module_id\":700000000002,\"recipe_id\":129,\"runs\":1},\"sentAt\":%d,\"expiresAt\":%d}\n\n", now, now+30000)
		quiet(w, r)
	}
	for name, c := range map[string]struct {
		args []string
		want string
		acts int
	}{
		"with --produce": {[]string{"--produce"}, `{"reply":{"job_id":5,"runs":1},"kind":"ok"}`, 1},
		"read-only":      {nil, `"kind":"not_allowed"`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProducing(t, "server", mayProduce, call)
			p.run(t, 20*time.Second, c.args...)
			if len(p.results) == 0 || !strings.Contains(p.results[0], c.want) || len(acted(t)) != c.acts {
				t.Errorf("%q %q", p.results, acted(t))
			}
			lines, _ := journal.Tail(os.Getenv("LAGRANGE_BRIDGE_HOME"), 100)
			if !strings.Contains(strings.Join(lines, "\n"), `"source":"server"`) {
				t.Errorf("%q", lines)
			}
		})
	}
}

// A click of the pilot on the site: the engine may be anywhere.
func TestRunCollectsForThePilot(t *testing.T) {
	call := func(w http.ResponseWriter, r *http.Request) {
		now := time.Now().UnixMilli()
		fmt.Fprintf(w, "event: hello\ndata: {\"pollMs\":15000,\"serverTime\":%d}\n\n", now)
		fmt.Fprintf(w, "event: call\nid: AAAAAAAAAAAAAAAAAAAAAA\ndata: {\"id\":\"AAAAAAAAAAAAAAAAAAAAAA\",\"origin\":\"pilot\",\"command\":\"collect_output\",\"arguments\":{\"module_id\":700000000002},\"sentAt\":%d,\"expiresAt\":%d}\n\n", now, now+30000)
		quiet(w, r)
	}
	for name, c := range map[string]struct {
		args []string
		want string
		acts int
	}{
		"engine on the site": {[]string{"--produce"}, `"kind":"ok"`, 1},
		"engine here":        {[]string{"--produce", "--engine", "local"}, `"kind":"ok"`, 1},
		"another module":     {[]string{"--produce", "--only", "5"}, `"kind":"not_allowed"`, 0},
		"read-only":          {nil, `"kind":"not_allowed"`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProducing(t, "server", mayProduce, call)
			os.WriteFile(os.Getenv("CMD_GP_JOB"), nil, 0o600)
			p.run(t, 20*time.Second, c.args...)
			if len(p.results) == 0 || !strings.Contains(p.results[0], c.want) || len(acted(t)) != c.acts {
				t.Errorf("%q %q", p.results, acted(t))
			}
			lines, _ := journal.Tail(os.Getenv("LAGRANGE_BRIDGE_HOME"), 100)
			if !slices.ContainsFunc(lines, func(l string) bool {
				return strings.Contains(l, `"source":"pilot"`) && strings.Contains(l, `"collect_output"`)
			}) {
				t.Errorf("%q", lines)
			}
		})
	}
}

func TestRunSaysWhyItDoesNotProduce(t *testing.T) {
	for name, c := range map[string]struct {
		scope   []string
		prepare func(dir string)
		want    string
	}{
		"link": {[]string{"bridge:read"}, func(string) {}, "run `lagrange-bridge link --produce --force`"},
		"state": {mayProduce, func(dir string) { os.WriteFile(filepath.Join(dir, "engine.json"), []byte("{"), 0o600) },
			"the saved state of the engine cannot be read"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProducing(t, "local", c.scope, quiet)
			p.afterState = true
			c.prepare(os.Getenv("LAGRANGE_BRIDGE_HOME"))
			if out := p.run(t, 60*time.Second, "--produce", "--engine", "local"); !strings.Contains(out, "production: errors, ") || !strings.Contains(out, c.want) {
				t.Error(out)
			}
			if got := acted(t); got != nil || slices.Contains(p.paths, "/bridge/plan") || !slices.Contains(p.paths, "/bridge/state") {
				t.Errorf("%q %q", got, p.paths)
			}
		})
	}
}

func TestRunFlags(t *testing.T) {
	environment(t, approving)
	for args, want := range map[string]string{
		"--engine local":                                 "need --produce",
		"--only 7":                                       "need --produce",
		"--produce --engine both":                        "server or local",
		"--produce --only x":                             "--only takes module ids",
		"--produce --only ":                              "at least one",
		"--produce --engine local --only 7":              "not linked",
		"--produce --actions-per-tick 1":                 "need --produce --engine local",
		"--action-pause 2s":                              "need --produce --engine local",
		"--produce --engine local --actions-per-tick 17": "from 0 to 16",
		"--produce --engine local --actions-per-tick -1": "from 0 to 16",
		"--produce --engine local --action-pause 0s":     "from 200ms",
		"--produce --engine local --actions-per-tick 1 --action-pause 3s": "not linked",
	} {
		if code, _, errOut := cli(t, append([]string{"run"}, strings.Split(args, " ")...)...); code == 0 || !strings.Contains(errOut, want) {
			t.Errorf("%s: %d %s", args, code, errOut)
		}
	}
}

func TestStatusShowsTheLayers(t *testing.T) {
	environment(t, approving)
	data, _ := json.Marshal(map[string]any{"at": time.Now(), "site": "ok", "game": "running", "production": map[string]any{
		"pairing": "ok", "link": "ok", "local": "on, engine in this bridge", "site": "paused, mode local", "engine": "not producing: paused on the site",
		"only": []string{"7", "8"}, "last": map[string]any{"at": time.Now(), "text": "Lens x2: sta\x1brted"}}})
	os.WriteFile(os.Getenv("LAGRANGE_BRIDGE_HOME")+"/status.json", data, 0o600)
	_, out, _ := cli(t, "status")
	for _, want := range []string{"production: not producing: paused on the site\n", "pairing in the game: ok\n", "link to the site: ok\n", "this computer: on, engine in this bridge\n", "on the site: paused, mode local\n", "only in modules: 7, 8\n", "Lens x2: sta rted\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q: %s", want, out)
		}
	}
}

// The same for --loot: neither flag turns on what belongs to the other.
func TestOnlyItsFlagLetsTheBridgePickUp(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{nil, false}, {[]string{"--produce"}, false}, {[]string{"--loot"}, true}, {[]string{"--produce", "--loot"}, true},
	} {
		options, err := runFlags(c.args, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		loop := &bridge.Loop{}
		if err := setUpProduction(loop, options, dir, gp.Exec{Command: []string{"none"}}, nil, &auth.Source{Store: auth.OpenStore(dir)}, journal.New(dir)); err != nil {
			t.Fatal(err)
		}
		acts, reads := loop.Produce.Caller.Game.(gp.Exec), loop.GP.(gp.Exec)
		if acts.Loot != c.want || acts.Look != c.want || reads.Look != c.want || loop.Calls.Loot != c.want || loop.Produce.Gate.Loot != c.want {
			t.Errorf("%q: %v %v %v %v %v", c.args, acts.Loot, acts.Look, reads.Look, loop.Calls.Loot, loop.Produce.Gate.Loot)
		}
		if reads.Loot {
			t.Errorf("%q: the readings may pick things up", c.args)
		}
	}
}

func TestLinkAsksForPickUpOnlyWithItsFlag(t *testing.T) {
	for flags, want := range map[string]string{
		"": `"scope":"bridge:read"`, "--produce": `"scope":"bridge:read bridge:produce"`,
		"--loot": `"scope":"bridge:read bridge:loot"`, "--produce --loot": `"scope":"bridge:read bridge:produce bridge:loot"`,
	} {
		var asked string
		environment(t, func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			asked = string(body)
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"invalid_scope","message":"invalid_scope"}`)
		})
		_, _, errOut := cli(t, append([]string{"link"}, strings.Fields(flags)...)...)
		if !strings.Contains(asked, want) || strings.Contains(flags, "--loot") != strings.Contains(errOut, "run link without --loot") {
			t.Errorf("%q: %s %s", flags, asked, errOut)
		}
	}
}

// Three switches keep a bridge from acting, and each must follow --produce by
// itself: one that is always on would go unnoticed behind the others.
func TestOnlyTheFlagLetsTheBridgeAct(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{nil, false}, {[]string{"--loot"}, false}, {[]string{"--produce"}, true}, {[]string{"--produce", "--engine", "local"}, true},
	} {
		options, err := runFlags(c.args, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		loop := &bridge.Loop{}
		if err := setUpProduction(loop, options, dir, gp.Exec{Command: []string{"none"}}, nil, &auth.Source{Store: auth.OpenStore(dir)}, journal.New(dir)); err != nil {
			t.Fatal(err)
		}
		if got := loop.Produce.Caller.Game.(gp.Exec).Produce; got != c.want {
			t.Errorf("%q: gp.Exec.Produce is %v", c.args, got)
		}
		if loop.Calls.Produce != c.want {
			t.Errorf("%q: remote.Calls.Produce is %v", c.args, loop.Calls.Produce)
		}
		if loop.Produce.Gate.Local != c.want {
			t.Errorf("%q: Gate.Local is %v", c.args, loop.Produce.Gate.Local)
		}
		// The bridge's own readings never need to act.
		if loop.GP.(gp.Exec).Produce {
			t.Errorf("%q: the readings may act", c.args)
		}
	}
}

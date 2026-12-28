package bridge

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/engine"
)

// shop is a factory whose modules differ, with the times calls take in the live game.
type shop struct {
	names []string
	most  map[string]int           // runs in a job, by recipe
	run   map[string]time.Duration // the time of a run
	// remote is what a call takes on top if the engine is on the site.
	remote time.Duration
}

// Two of the modules have the same name, and the plan has work for both. The assembler and the
// printer have steps that wait for input, too.
var fiveModules = shop{
	names: []string{"Emergency Processor", "Emergency Processor", "Matter Processor", "Emergency Printer", "Emergency Assembler"},
	most:  map[string]int{"12": 25, "13": 50, "20": 2, "30": 1},
	run:   map[string]time.Duration{"12": 2400 * time.Millisecond, "13": 2400 * time.Millisecond, "20": 5 * second, "30": 45 * second},
}

const fivePlan = `{"goal":"1700000000000","printOrder":[
	{"module":"P #700000000002","item":"Ore","recipeId":12,"runs":2000},
	{"module":"P #700000000003","item":"Ore","recipeId":12,"runs":2000},
	{"module":"P #700000000004","item":"Ore","recipeId":13,"runs":4000},
	{"module":"P #700000000005","item":"Plate","recipeId":20,"runs":1000},
	{"module":"P #700000000006","item":"Frame","recipeId":30,"runs":1000},
	{"module":"P #700000000005","item":"A","recipeId":1001,"runs":3},{"module":"P #700000000005","item":"B","recipeId":1002,"runs":1},
	{"module":"P #700000000006","item":"C","recipeId":1003,"runs":3},{"module":"P #700000000006","item":"D","recipeId":1004,"runs":1}]}`

type shopResult struct {
	collected, idle, calls, worst, actions int
	recipes                                int           // calls of list_recipes
	second                                 int           // jobs started in the second module of a name
	longest                                time.Duration // between two snapshots
}

// work runs the shop for ten minutes, after one to get going.
func (s shop) work(t *testing.T, perTick int) (got shopResult) {
	r := newProdRig(t, "local", func(r *prodRig) {
		r.perTick = perTick
		r.factory.modules = []string{"700000000002", "700000000003", "700000000004", "700000000005", "700000000006"}
		r.site.plan = fivePlan
	})
	r.watchPairs()
	watch := r.factory.hold
	collects, freezes := 0, []time.Duration{3 * second, 5 * second, 4 * second, 7 * second, 3 * second}
	r.factory.hold = func(command string) {
		took := map[string]time.Duration{"start_job": 2 * second, "control status": 400 * time.Millisecond}[command]
		switch {
		case command == "collect_output":
			took = freezes[collects%len(freezes)]
			collects++
		case took == 0:
			took = second
		}
		if s.remote > 0 && (command == "start_job" || command == "collect_output") {
			took += 3 * second // The bridge looks at the game after each action.
		}
		r.clock.advance(took + s.remote)
		watch(command)
	}
	r.factory.shop = &s
	r.pass(time.Minute)
	r.factory.calls, r.factory.made = nil, 0
	from, posts := r.clock.Now(), r.harness.site.count()
	for range 10 {
		before := len(r.factory.calls)
		r.pass(from.Add(time.Duration(1+got.actions) * time.Minute).Sub(r.clock.Now()))
		got.actions++ // The minutes, until the end.
		got.worst = max(got.worst, len(r.factory.calls)-before)
	}
	to := r.clock.Now()
	busy := time.Duration(0)
	for _, ran := range r.factory.ran {
		if begin, end := later(ran[0], from), earlier(ran[1], to); end.After(begin) {
			busy += end.Sub(begin)
		}
	}
	for i, p := range r.harness.site.posts[posts+1:] {
		got.longest = max(got.longest, time.Duration(p.At-r.harness.site.posts[posts+i].At)*time.Millisecond)
	}
	got.idle = int((to.Sub(from)*time.Duration(len(r.factory.modules)) - busy).Seconds())
	for i, command := range r.factory.calls {
		if command == "list_recipes" {
			got.recipes++
		}
		if command == "start_job" && strings.Contains(r.factory.args[len(r.factory.args)-len(r.factory.calls)+i], r.factory.modules[1]) {
			got.second++
		}
	}
	got.collected, got.calls, got.actions = r.factory.made, len(r.factory.calls), r.factory.actions()
	return got
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// recipe is the answer to list_recipes: 12 and 13 take the same ore.
func (s shop) recipe(id string) string {
	if len(id) == 4 {
		return fmt.Sprintf(`{"recipes":[{"recipe_id":%s,"name":"R%s","max_runs":5,"runs_covered":0,"run_seconds":9.0,"inputs_per_run":[{"name":"Rare","type_id":9,"per_run":1.0,"you_have":0,"stacks":[]}]}]}`, id, id)
	}
	ore := map[string]string{"12": "501", "13": "501"}[id]
	if ore == "" {
		ore = "5" + id
	}
	return fmt.Sprintf(`{"recipes":[{"recipe_id":%s,"name":"R%s","max_runs":%d,"runs_covered":100000,"run_seconds":%g,"outputs_per_run":[{"type_id":95325,"per_run":1}],
		"inputs_per_run":[{"name":"Input","type_id":%s,"per_run":1.0,"you_have":100000.0,"stacks":[{"item_id":72000%s}]}]}]}`, id, id, s.most[id], s.run[id].Seconds(), ore, ore)
}

// The case of the live game: five modules with jobs of ten seconds to two minutes.
func TestFiveModulesWorkSideBySide(t *testing.T) {
	old, now := fiveModules.work(t, 1), fiveModules.work(t, 0)
	t.Logf("one action in a tick: %+v", old)
	t.Logf("rounds:               %+v", now)
	if now.collected*10 < old.collected*18 || now.idle*10 > old.idle*7 {
		t.Error("rounds are hardly faster")
	}
	if now.second < 5 {
		t.Errorf("%d jobs in the second module of a name", now.second)
	}
	if now.worst > 60 {
		t.Errorf("%d calls in a minute", now.worst)
	}
	remote := fiveModules
	remote.remote = 500 * time.Millisecond
	t.Logf("with the calls through the site: %+v, before %+v", remote.work(t, 0), remote.work(t, 1))
	if engine.MaxActionsPerTick > 16 {
		t.Error("more actions in a tick than the client was asked to bear")
	}
}

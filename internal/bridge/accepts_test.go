package bridge

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

// The hold has two stacks of type 5, of which one has lost the trait, one of type 6, and
// one of type 9, which no recipe takes.
const acceptsHold = `{"containers":[{"container_id":4100000000003,"name":"Zz Box","capacity":100,"used":1,"free":99,"dedicated":false}],"items":[
	{"item_id":4100000000011,"container_id":4100000000003,"type_id":5,"type_name":"Silica","quantity":100.5,"unit":"kg"},
	{"item_id":4100000000012,"container_id":4100000000003,"type_id":5,"type_name":"Silica","quantity":40,"unit":"kg"},
	{"item_id":4100000000013,"container_id":4100000000003,"type_id":6,"type_name":"Lens","quantity":2,"unit":"units"},
	{"item_id":4100000000014,"container_id":4100000000003,"type_id":9,"type_name":"Rock","quantity":7,"unit":"units"}]}`

// acceptsReply is list_recipes of recipe 66, of which every run takes any type with a trait
// and a Lens. Its stacks are those that qualify.
const acceptsReply = `{"module_id":700000000002,"recipes":[{"recipe_id":66,"name":"Zz Lens","max_runs":5,"runs_covered":0,"run_seconds":10,"outputs_per_run":[],"inputs_per_run":[
	{"index":0,"name":"Any item carrying: Zz","per_run":10,"qualifying_types":[{"type_id":5},{"type_id":7}],"you_have":100.5,"stacks":[{"item_id":4100000000011,"location_id":4100000000003,"quantity":100.5,"type_id":5,"type_name":"Silica"}]},
	{"index":1,"name":"Lens","per_run":1,"type_id":6,"you_have":2,"stacks":[{"item_id":4100000000013,"location_id":4100000000003,"quantity":2,"type_id":6,"type_name":"Lens"}]},
	{"index":2,"name":"Salt","per_run":1,"type_id":8,"you_have":0,"stacks":[]}]}]}`

const acceptsWant = `[{"recipe_id":66,"inputs":[[{"type_id":5,"quantity":100.5}],[{"type_id":6,"quantity":2}],[]]}]`

// newAcceptsRig has the engine wait for the input of recipe 66, so it asks about it.
func newAcceptsRig(t *testing.T, change ...func(*prodRig)) *prodRig {
	return newProdRig(t, "local", append([]func(*prodRig){func(r *prodRig) {
		r.harness.site.takesAccepts = true
		r.factory.cargo, r.factory.recipes = acceptsHold, acceptsReply
		r.factory.modules = []string{printerA}
		r.site.plan = `{"summary":"x","remaining":[{}],"printOrder":[{"module":"P #700000000002","item":"Lens","recipeId":66,"runs":3}],"goal":"1700000000000"}`
	}}, change...)...)
}

// told is what the site knows by now of what the game takes, "" if nothing.
func (r *prodRig) told() string {
	r.t.Helper()
	r.harness.site.mu.Lock()
	defer r.harness.site.mu.Unlock()
	for i := len(r.harness.site.posts) - 1; i >= 0; i-- {
		var cargo struct{ Accepts json.RawMessage }
		if s := r.harness.site.posts[i]; s.Cargo != nil {
			if err := json.Unmarshal(s.Cargo, &cargo); err != nil {
				r.t.Fatal(err)
			}
			return string(cargo.Accepts)
		}
	}
	return ""
}

func (r *prodRig) off() { r.site.set(func(p *site.Production) { p.State = "idle" }) }

func TestTheSiteHearsWhatTheGameTakes(t *testing.T) {
	r := newAcceptsRig(t)
	r.pass(3 * time.Minute)
	if got := r.told(); got != acceptsWant {
		t.Fatalf("%s", got)
	}
	// It goes out when it has changed, and otherwise only with the totals every 10 minutes.
	r.harness.site.mu.Lock()
	from := len(r.harness.site.posts)
	r.harness.site.mu.Unlock()
	r.pass(8 * time.Minute)
	whole := 0
	for _, s := range r.harness.site.posts[from:] {
		if s.Cargo != nil {
			whole++
		}
	}
	if whole > 1 {
		t.Errorf("sent %d times", whole)
	}
	sent, _ := json.Marshal(r.harness.site.posts)
	for _, secret := range []string{"Zz", "41000000000", "stacks", "qualifying", "location"} {
		if strings.Contains(string(sent), secret) {
			t.Errorf("%q is sent", secret)
		}
	}
}

func TestAcceptsGoOnlyToASiteThatTakesThem(t *testing.T) {
	r := newAcceptsRig(t, func(r *prodRig) { r.harness.site.takesAccepts = false })
	r.pass(3 * time.Minute)
	if got := r.told(); got != "" {
		t.Errorf("%s", got)
	}
	asked := r.factory.count("list_recipes")
	r.off()
	r.factory.cargo = strings.Replace(acceptsHold, `"quantity":2,`, `"quantity":3,`, 1)
	r.pass(3 * time.Minute)
	if n := r.factory.count("list_recipes"); n > asked+1 {
		t.Errorf("asked %d times for a site that does not take it", n-asked)
	}
}

// What the game said stays true while the hold has only less of it.
func TestAcceptsFollowTheCargo(t *testing.T) {
	stackOf := func(id int, typeID int, quantity float64) string {
		return fmt.Sprintf(`{"item_id":%d,"type_id":%d,"quantity":%v}`, id, typeID, quantity)
	}
	cargoOf := func(stacks ...string) []byte { return []byte(`{"items":[` + strings.Join(stacks, ",") + `]}`) }
	base := []string{stackOf(11, 5, 100), stackOf(12, 5, 40), stackOf(13, 6, 2)}
	reply := `{"recipes":[{"recipe_id":66,"inputs_per_run":[{"qualifying_types":[{"type_id":5},{"type_id":7}],"stacks":[{"item_id":11,"type_id":5,"quantity":100}]},{"type_id":6,"stacks":[{"item_id":13,"type_id":6,"quantity":2}]}]}]}`
	for name, c := range map[string]struct {
		cargo []byte
		want  string
	}{
		"the same":              {cargoOf(base[2], base[1], base[0]), `[{"recipe_id":66,"inputs":[[{"type_id":5,"quantity":100}],[{"type_id":6,"quantity":2}]]}]`},
		"less of it":            {cargoOf(stackOf(11, 5, 30), base[1]), `[{"recipe_id":66,"inputs":[[{"type_id":5,"quantity":30}],[]]}]`},
		"something else":        {cargoOf(append(base, stackOf(15, 9, 5))...), `[{"recipe_id":66,"inputs":[[{"type_id":5,"quantity":100}],[{"type_id":6,"quantity":2}]]}]`},
		"a new stack":           {cargoOf(append(base, stackOf(15, 7, 5))...), ""},
		"a stack that grew":     {cargoOf(stackOf(11, 5, 140), base[2]), ""},
		"the other one grew":    {cargoOf(base[0], stackOf(12, 5, 41), base[2]), ""},
		"nothing is left of it": {cargoOf(), `[{"recipe_id":66,"inputs":[[],[]]}]`},
	} {
		a := accepts{}
		a.read(cargoOf(base...))
		a.hear(nil, []byte(reply))
		a.read(c.cargo)
		if got := string(a.list); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
	}
	// A reply about all recipes has no stacks, and one that cannot be read says nothing.
	a := accepts{}
	a.read(cargoOf(base...))
	for _, reply := range []string{`{"recipes":[{"recipe_id":66,"inputs_per_run":[{"type_id":5}]}]}`, `{"recipes":3}`, `{"recipes":[{"recipe_id":"x","inputs_per_run":[{"stacks":[]}]},{"recipe_id":7,"inputs_per_run":[]}]}`} {
		a.hear(nil, []byte(reply))
	}
	a.read(cargoOf(base...))
	if a.list != nil {
		t.Errorf("%s", a.list)
	}
}

func TestAcceptsAreBounded(t *testing.T) {
	a := accepts{}
	a.read([]byte(`{"items":[]}`))
	for i := range 3 * maxAcceptRecipes {
		a.hear(nil, []byte(fmt.Sprintf(`{"recipes":[{"recipe_id":%d,"inputs_per_run":[{"type_id":5,"stacks":[]}]}]}`, i+1)))
	}
	a.hear(nil, []byte(`{"recipes":[{"recipe_id":9999,"inputs_per_run":[`+strings.TrimSuffix(strings.Repeat(`{"stacks":[]},`, maxAcceptInputs+1), ",")+`]}]}`))
	a.read([]byte(`{"items":[]}`))
	var list []json.RawMessage
	if err := json.Unmarshal(a.list, &list); err != nil || len(list) != maxAcceptRecipes || len(a.recipes) != maxAcceptRecipes || len(a.list) > maxAcceptBytes {
		t.Errorf("%d in the list, %d kept, %v", len(list), len(a.recipes), err)
	}
	if strings.Contains(string(a.list), `"recipe_id":1,`) || strings.Contains(string(a.list), "9999") {
		t.Error("the oldest is kept, or one with too many inputs")
	}
}

// With production off the engine asks nothing; the bridge asks once for each change.
func TestAcceptsAreAskedForOncePerChangeWhileProductionIsOff(t *testing.T) {
	r := newAcceptsRig(t)
	r.pass(2 * time.Minute)
	r.off()
	r.pass(time.Minute)
	asked := r.factory.count("list_recipes")
	r.pass(10 * time.Minute)
	if n := r.factory.count("list_recipes"); n != asked || r.told() != acceptsWant {
		t.Fatalf("asked %d times for nothing, %s", n-asked, r.told())
	}
	// Two more Lenses, and the game lists them.
	r.factory.cargo = strings.Replace(acceptsHold, `"quantity":2,`, `"quantity":4,`, 1)
	r.factory.recipes = strings.NewReplacer(`"quantity":2,`, `"quantity":4,`).Replace(acceptsReply)
	r.pass(3 * time.Minute)
	if n := r.factory.count("list_recipes"); n != asked+1 || r.told() != strings.Replace(acceptsWant, `"quantity":2}`, `"quantity":4}`, 1) {
		t.Errorf("asked %d times, %s", n-asked, r.told())
	}
	// A refusal is not repeated until the next change.
	r.factory.recipes = `{"data":{"code":"game_error","detail":{"reason":"unknown_module"}}}`
	r.factory.cargo = strings.Replace(acceptsHold, `"quantity":2,`, `"quantity":9,`, 1)
	r.pass(10 * time.Minute)
	if n := r.factory.count("list_recipes"); n != asked+2 || r.told() != "" {
		t.Errorf("asked %d times, %s", n-asked, r.told())
	}
}

func TestNoMoreThanAFewAreAskedForAtOnce(t *testing.T) {
	r := newAcceptsRig(t)
	r.pass(time.Minute)
	r.off()
	r.pass(time.Minute)
	for i := range 30 {
		r.loop.accepts.hear(map[string]json.RawMessage{"module_id": json.RawMessage(printerA)}, []byte(strings.Replace(acceptsReply, `"recipe_id":66`, fmt.Sprintf(`"recipe_id":%d`, 100+i), 1)))
	}
	asked := r.factory.count("list_recipes")
	r.factory.cargo = strings.Replace(acceptsHold, `"quantity":2,`, `"quantity":4,`, 1)
	r.loop.cargoRead = time.Time{}
	r.loop.hurry()
	r.pass(16 * second)
	if n := r.factory.count("list_recipes") - asked; n != maxAsked {
		t.Errorf("asked %d times at one reading of the cargo", n)
	}
}

// Nobody needs these answers in a hurry: a game that does not give them holds up nothing else.
func TestASilentListRecipesSlowsOnlyItself(t *testing.T) {
	r := newAcceptsRig(t)
	r.pass(time.Minute)
	r.off()
	r.pass(time.Minute)
	for i := range 20 {
		r.loop.accepts.hear(map[string]json.RawMessage{"module_id": json.RawMessage(printerA)}, []byte(strings.Replace(acceptsReply, `"recipe_id":66`, fmt.Sprintf(`"recipe_id":%d`, 100+i), 1)))
	}
	r.factory.cargo = strings.Replace(acceptsHold, `"quantity":2,`, `"quantity":4,`, 1)
	r.factory.lose = "list_recipes"
	asked, ships := r.factory.count("list_recipes"), r.factory.count("get_ship_state")
	for range 40 {
		r.pass(15 * second)
		if s := r.site.last(t); s.Game != "running" || r.loop.backoff != 0 {
			t.Fatalf("%s, backoff %v", s.Game, r.loop.backoff)
		}
	}
	if n := r.factory.count("list_recipes") - asked; n < 3 || n > 8 {
		t.Errorf("asked %d times in 10 minutes", n)
	}
	if n := r.factory.count("get_ship_state") - ships; n < 9 {
		t.Errorf("the ship was read %d times", n)
	}
	r.factory.lose = ""
	r.pass(10 * time.Minute)
	if got := r.told(); !strings.Contains(got, `"recipe_id":66`) {
		t.Errorf("%s", got)
	}
}

// A site gone back to an older version refuses the cargo with the list, and gets it without.
func TestASiteThatRefusesTheAcceptsGetsTheCargo(t *testing.T) {
	r := newAcceptsRig(t)
	r.pass(3 * time.Minute)
	r.harness.site.takesAccepts = false
	r.harness.site.refuse = func(s site.Snapshot) error {
		if strings.Contains(string(s.Cargo), "accepts") {
			return &site.APIError{Status: 400}
		}
		return nil
	}
	r.loop.forgetCargo()
	r.pass(3 * time.Minute)
	if got := r.told(); got != "" {
		t.Errorf("%s", got)
	}
	if s := r.site.last(t); s.Cargo == nil && !s.CargoSame {
		t.Errorf("no cargo any more: %+v", s)
	}
}

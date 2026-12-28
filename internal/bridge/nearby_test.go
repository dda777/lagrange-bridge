package bridge

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/nearby"
	"github.com/dda777/lagrange-bridge/internal/site"
)

const (
	chunk    = "9223372036827610871"
	jetCan   = "9223372036823060604"
	docked   = `{"approach":null,"docked":true,"docking_mode":false,"gap":null,"magnet":null,"target_id":null,"tilt_degrees":null}`
	undocked = `{"approach":null,"docked":false,"docking_mode":false,"gap":null,"magnet":null,"target_id":null,"tilt_degrees":null}`
	taken    = `{"ball_id":"9223372036827610871","issued":true,"pending":false,"type_name":"Lampblack"}`
)

// recorded is the reply of the live game from the tests of nearby: pilots, ships
// and names in it start with "Zz".
func recorded() string {
	b, err := os.ReadFile("../nearby/testdata/list_nearby.json")
	if err != nil {
		panic(err)
	}
	return string(b)
}

// newLootRig is a bridge with --loot alone, for a site that takes the list.
func newLootRig(t *testing.T, change ...func(*prodRig)) *prodRig {
	return newProdRig(t, "server", append([]func(*prodRig){func(r *prodRig) {
		r.gate.Local, r.gate.Loot = false, true
		r.gate.Scope = func() ([]string, error) { return []string{"bridge:read", "bridge:loot"}, nil }
		r.harness.site.takesNearby, r.harness.site.takesDocked = true, true
		r.factory.nearby, r.factory.picked, r.factory.dock = recorded(), taken, undocked
	}}, change...)...)
}

// told is what s says of --loot, or "" if nothing.
func told(s site.Snapshot) string {
	if s.Bridge.Loot == nil {
		return ""
	}
	return strconv.FormatBool(*s.Bridge.Loot)
}

func on(s site.Snapshot) bool { return told(s) == "true" }

func ballOf(id string) string { return `{"ball_id":"` + id + `"}` }

func TestTheListGoesOutWhenItChanged(t *testing.T) {
	r := newLootRig(t)
	r.tick()
	if s := r.site.last(t); s.Nearby != nil || s.Bridge.Loot != nil || r.factory.count("list_nearby") != 0 {
		t.Fatalf("the site has not said that it takes the list: %+v", s)
	}
	r.wait()
	s := r.site.last(t)
	var items []nearby.Item
	if !on(s) || s.Nearby == nil || s.Nearby.Same || json.Unmarshal(s.Nearby.Items, &items) != nil || len(items) != 15 || s.Nearby.At != r.clock.Now().UnixMilli() {
		t.Fatalf("%+v", s.Nearby)
	}
	first := s.Nearby.At
	// Every 30 s and not with each snapshot, and only once while nothing changes.
	for i := range 6 {
		r.wait()
		s := r.site.last(t)
		if s.Nearby == nil || !s.Nearby.Same || s.Nearby.Items != nil || s.Nearby.At != first+int64((i+1)/2)*30_000 {
			t.Fatalf("%d: %+v", i, s.Nearby)
		}
	}
	if n := r.factory.count("list_nearby"); n != 4 {
		t.Errorf("%d readings in 90 s", n)
	}
	r.factory.nearby = `{"objects":[]}`
	r.wait()
	r.wait()
	if s := r.site.last(t); s.Nearby == nil || s.Nearby.Same && string(s.Nearby.Items) != "" {
		t.Fatalf("%+v", s.Nearby)
	}
	posts := r.harness.site.posts
	if string(posts[len(posts)-2].Nearby.Items)+string(posts[len(posts)-1].Nearby.Items) != "[]" {
		t.Error("the empty list was not sent")
	}
	// A site that has lost it gets it again.
	r.harness.site.needNearby = true
	r.wait()
	r.wait()
	if s := r.site.last(t); string(s.Nearby.Items) != "[]" {
		t.Errorf("%+v", s.Nearby)
	}
}

// The hard promise: what the game says about others never leaves the computer.
func TestNoPilotAndNoShipIsSent(t *testing.T) {
	r := newLootRig(t)
	for range 4 {
		r.wait()
	}
	// The texts the game may put into the replies to a pick-up too.
	for _, reply := range []string{
		`{"taken":[{"type_name":"Zz"}],"containers":[{"name":"Zz bin"}],"cargo_full":true,"prompt_id":7}`,
		`{"code":-32000,"data":{"code":"game_error","detail":{"reason":"Zz Pilot 1 is here","game_reason":"Zz Pilot"}},"message":"Zz Pilot 1"}`,
		`{"error":"Zz Pilot"}`, `{"code":"Zz Pilot"}`, `Zz Pilot`,
	} {
		r.factory.picked = reply
		r.byPilot(pilot, "take", ballOf(chunk))
	}
	if r.factory.count("take") != 5 {
		t.Fatalf("%q", r.factory.calls)
	}
	r.harness.site.mu.Lock()
	defer r.harness.site.mu.Unlock()
	sent, _ := json.Marshal([]any{r.harness.site.posts, r.site.answers, r.site.decisions})
	if !strings.Contains(string(sent), "Lampblack") {
		t.Fatal("the list was not sent")
	}
	for _, secret := range []string{"Zz", "2112", "Assembly", "9223372036851439860", "9223372036824209612", "owner", "Entry Beacon"} {
		if strings.Contains(string(sent), secret) {
			t.Errorf("%q is sent", secret)
		}
	}
}

// The same for the can of 28.12.2026 and for the ship this one is docked to.
func TestNothingOfTheCanAndTheHostIsSent(t *testing.T) {
	can, err := os.ReadFile("../nearby/testdata/list_nearby_jetcan.json")
	if err != nil {
		t.Fatal(err)
	}
	r := newLootRig(t, func(r *prodRig) {
		r.factory.nearby = strings.Replace(string(can), `"name": ""`, `"name": "Zz Named"`, 1)
		r.factory.dock = `{"approach":{"name":"Zz Host"},"docked":true,"docking_mode":true,"gap":7.25,"magnet":"Zz","target_id":"9223372036823112205","tilt_degrees":8.5,"message":"Zz Pilot"}`
	})
	r.wait()
	r.wait()
	for _, reply := range []string{
		`{"code":-32000,"data":{"code":"game_error","detail":{"reason":"docked"}},"message":"The ship is docked: undock first (undock)"}`,
		`{"items":[{"type_id":97946,"type_name":"Lampblack","quantity":5,"volume":1,"owner_name":"Zz Owner"}],"owner_name":"Zz Owner"}`,
	} {
		r.factory.picked = reply
		r.byPilot(pilot, "list_container", ballOf(jetCan))
		r.byPilot(pilot, "loot", ballOf(jetCan))
	}
	if s := r.site.last(t); s.Nearby == nil || s.Nearby.Docked == nil || !*s.Nearby.Docked {
		t.Fatalf("%+v", s.Nearby)
	}
	r.harness.site.mu.Lock()
	defer r.harness.site.mu.Unlock()
	sent, _ := json.Marshal([]any{r.harness.site.posts, r.site.answers, r.site.decisions})
	if !strings.Contains(string(sent), jetCan) || !strings.Contains(string(sent), `"kind":"game","reason":"docked"`) {
		t.Fatalf("the can or the reason was not sent: %s", sent)
	}
	for _, secret := range []string{"Zz", "Zz Owner", "2112000001", "1000004876630", "owner", "9223372036823112205", "target", "docking_mode", "magnet", "7.25", "8.5", "undock"} {
		if strings.Contains(string(sent), secret) {
			t.Errorf("%q is sent", secret)
		}
	}
}

// told of the dock: "true", "false" or "null".
func dockOf(s site.Snapshot) string {
	if s.Nearby == nil {
		return "no list"
	}
	text, _ := json.Marshal(s.Nearby.Docked)
	return string(text)
}

func TestWhetherTheShipIsDocked(t *testing.T) {
	refusal := `{"data":{"code":"game_error","detail":{"reason":"busy"}}}`
	r := newLootRig(t)
	r.wait()
	for _, c := range [][2]string{{docked, "true"}, {undocked, "false"}, {docked, "true"}, {refusal, "null"}, {docked, "true"}, {`{"docked":"yes"}`, "null"}, {`{"code":"not_paired"}`, "null"}, {docked, "true"}} {
		r.factory.dock = c[0]
		r.wait()
		r.wait()
		// The list that did not change says it too.
		if s := r.site.last(t); dockOf(s) != c[1] || s.Game != "running" || r.loop.status.Game != "running" {
			t.Errorf("%s: %s", c[0], dockOf(s))
		}
	}
	if n, list := r.factory.count("get_dock_status"), r.factory.count("list_nearby"); n != list {
		t.Errorf("%d readings of the dock, %d of the list", n, list)
	}
	if got := r.byPilot(pilot, "get_dock_status", `{}`); got != "not_allowed {}" {
		t.Error(got)
	}
}

func TestTheDockIsNotReadForNobody(t *testing.T) {
	for name, change := range map[string]func(*prodRig){
		"no flag":       func(r *prodRig) { r.gate.Loot = false },
		"an older site": func(r *prodRig) { r.harness.site.takesDocked = false },
	} {
		r := newLootRig(t, change)
		for range 5 {
			r.wait()
		}
		if s := r.site.last(t); r.factory.count("get_dock_status") != 0 || s.Nearby != nil && s.Nearby.Docked != nil {
			t.Errorf("%s: %+v", name, s.Nearby)
		}
	}
}

// A get_dock_status without an answer slows neither the list nor the engine.
func TestASilentDockStatusSlowsOnlyItself(t *testing.T) {
	r := newLootRig(t)
	r.wait()
	r.factory.lose = "get_dock_status"
	for range 40 {
		r.wait()
		if s := r.site.last(t); s.Nearby != nil && s.Nearby.Docked != nil {
			t.Fatal("docked is told without a reading")
		}
	}
	// 10 minutes: the list every 30 s, the dock after 30, 60 and then every 120 s.
	if list, dock := r.factory.count("list_nearby"), r.factory.count("get_dock_status"); list < 19 || dock < 4 || dock > 8 || r.loop.backoff != 0 || r.loop.around.pause != 0 {
		t.Errorf("list %d, dock %d", list, dock)
	}
	r.factory.lose = ""
	for range 10 {
		r.wait()
	}
	if s := r.site.last(t); dockOf(s) != "false" {
		t.Error(dockOf(s))
	}
}

// A site gone back to a version without the field loses the field, not the list.
func TestASiteThatRefusesDockedKeepsTheList(t *testing.T) {
	r := newLootRig(t)
	r.wait()
	r.wait()
	r.harness.site.takesDocked = false
	r.harness.site.refuse = func(s site.Snapshot) error {
		if s.Nearby != nil && s.Nearby.Docked != nil {
			return &site.APIError{Status: 400}
		}
		return nil
	}
	posts := r.harness.site.count()
	for range 5 {
		r.wait()
	}
	if s := r.site.last(t); s.Nearby == nil || r.harness.site.count()-posts != 4 {
		t.Errorf("%+v, %d snapshots of 5", s.Nearby, r.harness.site.count()-posts)
	}
}

func TestNothingIsReadWithoutTheFlagTheLinkAndTheSite(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*prodRig)
		loot   string // what the site hears of --loot: "" nothing
	}{
		"no flag": {func(r *prodRig) { r.gate.Loot = false }, "false"},
		"--produce for --loot": {func(r *prodRig) {
			r.gate.Loot, r.gate.Local = false, true
			r.gate.Scope = func() ([]string, error) { return []string{"bridge:read", "bridge:produce", "bridge:loot"}, nil }
		}, "false"},
		"a link without the right": {func(r *prodRig) {
			r.gate.Scope = func() ([]string, error) { return []string{"bridge:read", "bridge:produce"}, nil }
		}, "true"},
		"an older site": {func(r *prodRig) { r.harness.site.takesNearby = false }, ""},
	} {
		r := newLootRig(t, c.change)
		for range 5 {
			r.wait()
		}
		if s := r.site.last(t); r.factory.count("list_nearby") != 0 || s.Nearby != nil || told(s) != c.loot {
			t.Errorf("%s: %+v", name, s)
		}
		if got := r.byPilot(pilot, "take", ballOf(chunk)); got != "not_allowed {}" {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestPickingUp(t *testing.T) {
	r := newLootRig(t)
	r.wait()
	r.wait()
	reads, cargo := r.factory.count("list_nearby"), r.factory.count("list_cargo")
	if got := r.byPilot(pilot, "take", ballOf(chunk)); got != "ok {}" {
		t.Error(got)
	}
	if got := r.factory.args[len(r.factory.args)-1]; got != ballOf(chunk) {
		t.Error(got)
	}
	// Both are read anew, once the harpoon has had its time.
	if d := r.wait(); d != settleFor || r.factory.count("list_nearby") != reads+1 || r.factory.count("list_cargo") != cargo+1 {
		t.Errorf("after %v: %q", d, r.factory.calls)
	}
	for _, c := range [][3]string{
		{pilot, "take", ballOf("5")}, {pilot, "loot", ballOf(chunk)}, {pilot, "loot", ballOf("9223372036826305802")}, // The wreck is 5 km away.
		{pilot, "take", `{"ball_id":"` + chunk + `","module_id":1}`}, {pilot, "take", `{}`}, {pilot, "take", `null`},
		{pilot, "list_nearby", `{"distance":10000,"category_ids":[25]}`}, {pilot, "list_prompts", `{}`}, {pilot, "answer_prompt", `{}`},
		{pilot, "collect_output", outputA}, {`"engine"`, "take", ballOf(chunk)}, {`""`, "take", ballOf(chunk)},
	} {
		r := newLootRig(t)
		r.wait()
		r.wait()
		calls := len(r.factory.calls)
		if got := r.byPilot(c[0], c[1], c[2]); got != "not_allowed {}" || len(r.factory.calls) != calls {
			t.Errorf("%q: %s %q", c, got, r.factory.calls[calls:])
		}
	}
}

// The bridge tells that the game asks something and never looks or answers.
func TestAPromptIsLeftToThePilot(t *testing.T) {
	r := newLootRig(t)
	r.wait()
	r.wait()
	calls := len(r.factory.calls)
	r.factory.picked = `{"taken":[{}],"cargo_full":true,"prompt_id":77}`
	if got := r.byPilot(pilot, "take", ballOf(chunk)); got != `ok {"cargo_full":true,"prompt":true}` {
		t.Error(got)
	}
	if len(r.factory.calls) != calls+1 {
		t.Errorf("%q", r.factory.calls[calls:])
	}
}

func TestTheListEndsWithTheReading(t *testing.T) {
	station := `{"code":-32000,"data":{"code":"not_in_space"},"message":"x"}`
	for name, reply := range map[string]string{"in a station": station, "refused": `{"data":{"code":"game_error","detail":{"reason":"disconnected"}}}`, "no list": `{"things":[]}`} {
		r := newLootRig(t)
		r.wait()
		r.wait()
		r.factory.nearby = reply
		r.wait()
		r.wait()
		s := r.site.last(t)
		if s.Nearby != nil || !on(s) || s.Game != "running" || r.loop.status.Game != "running" || r.loop.backoff != 0 {
			t.Errorf("%s: %+v %s", name, s, r.loop.status.Game)
		}
		if got := r.byPilot(pilot, "take", ballOf(chunk)); got != "not_allowed {}" {
			t.Errorf("%s: %s", name, got)
		}
		r.factory.nearby = recorded()
		for range 3 {
			r.wait()
		}
		if s := r.site.last(t); s.Nearby == nil {
			t.Errorf("%s: no list after it", name)
		}
	}
}

// A site that has gone back to an older version refuses the whole snapshot for a
// field it does not know.
func TestASiteThatRefusesTheListGetsTheRest(t *testing.T) {
	r := newLootRig(t)
	r.wait()
	r.wait()
	r.harness.site.refuse = func(s site.Snapshot) error {
		if s.Nearby != nil || s.Bridge.Loot != nil {
			return &site.APIError{Status: 400}
		}
		return nil
	}
	posts := r.harness.site.count()
	r.wait()
	for range 8 {
		r.wait()
	}
	// The first is sent again without Docked, the second without the list.
	if n := r.harness.site.count() - posts; n != 7 {
		t.Errorf("%d snapshots of 9 were taken", n)
	}
	if s := r.site.last(t); s.Industry == nil || s.Cargo == nil && !s.CargoSame {
		t.Errorf("%+v", s)
	}
	r.harness.site.refuse = nil
	for end := r.clock.Now().Add(nearbyRefusedFor); r.clock.Now().Before(end); {
		r.wait()
	}
	r.wait()
	if s := r.site.last(t); s.Nearby == nil {
		t.Error("the list never comes back")
	}
}

// Seen live on 28.12.2026: the client froze over a collect, ghostprotocol gave up
// after 15 s although the game had carried it out, the reading right after failed
// too, and the bridge then left the game alone for 30 s.
func TestAfterAnActionThatStalledTheClientTheBridgeIsBackSoon(t *testing.T) {
	r := newProdRig(t, "local", func(r *prodRig) { r.site.production.State = "idle" })
	r.ready(printerA, 90)
	r.tick()
	r.factory.lose = "collect_output"
	if got := r.byPilot(pilot, "collect_output", outputA); got != "pipe {}" {
		t.Fatal(got)
	}
	reads := r.factory.count("list_industry")
	r.factory.lose = "list_industry"
	if d := r.wait(); d != settleFor || r.factory.count("list_industry") != reads+1 {
		t.Errorf("the first reading after %v", d)
	}
	r.factory.lose = ""
	if d := r.wait(); d != pipeAfterAction || r.factory.count("list_industry") != reads+2 {
		t.Errorf("the second reading after %v", d)
	}
	if s := r.site.last(t); strings.Contains(string(s.Industry), `"ready"`) || r.loop.backoff != 0 {
		t.Errorf("%s", s.Industry)
	}
	// Another failure, with no action before it, gets the usual pause.
	r.clock.advance(stalledFor)
	r.factory.lose = "list_industry"
	r.wait()
	if r.loop.backoff != pipeFirst {
		t.Error(r.loop.backoff)
	}
}

func TestTheReadingsTakeTurnsWithTheOthers(t *testing.T) {
	r := newLootRig(t, func(r *prodRig) {
		r.gate.Local = true
		r.gate.Scope = func() ([]string, error) { return []string{"bridge:read", "bridge:produce", "bridge:loot"}, nil }
	})
	r.pass(10 * time.Minute) // The fake game panics on two calls at once.
	if n := r.factory.count("list_nearby"); n < 18 || n > 20 {
		t.Error(fmt.Sprint(n, " readings in 10 minutes"))
	}
}

// A list_nearby that gets no answer slows that reading only: the engine goes on
// at its usual rate.
func TestASilentListNearbyDoesNotStopProduction(t *testing.T) {
	run := func(silent bool) *prodRig {
		r := newProdRig(t, "local", func(r *prodRig) {
			r.gate.Loot = true
			r.gate.Scope = func() ([]string, error) { return []string{"bridge:read", "bridge:produce", "bridge:loot"}, nil }
			r.harness.site.takesNearby = true
			r.factory.nearby = recorded()
			if silent {
				r.factory.lose = "list_nearby"
			}
			// ghostprotocol gives up after 15 s.
			r.factory.hold = func(command string) {
				if silent && command == "list_nearby" {
					r.clock.advance(15 * second)
				}
			}
		})
		r.pass(10 * time.Minute)
		return r
	}
	heard, silent := run(false), run(true)
	if got, want := silent.factory.actions(), heard.factory.actions(); want < 10 || got < want-2 {
		t.Errorf("%d actions, %d while list_nearby answers", got, want)
	}
	// 30, 60 and then every 120 s.
	if n := silent.factory.count("list_nearby"); n < 3 || n > 8 {
		t.Errorf("list_nearby asked %d times in 10 minutes", n)
	}
	if silent.loop.status.Game != "running" || silent.loop.backoff != 0 {
		t.Errorf("%s, backoff %v", silent.loop.status.Game, silent.loop.backoff)
	}
}

// The list read last stays, with its own time, so the site shows it as old; the
// reading comes back once the game answers.
func TestASilentListNearbyKeepsTheOldList(t *testing.T) {
	r := newLootRig(t)
	r.wait()
	r.wait()
	read := r.site.last(t).Nearby.At
	r.factory.lose = "list_nearby"
	for range 12 {
		r.wait()
		if s := r.site.last(t); s.Nearby == nil || s.Nearby.At != read || s.Game != "running" {
			t.Fatalf("%+v", s.Nearby)
		}
	}
	r.factory.lose = ""
	for range 12 {
		r.wait()
	}
	if s := r.site.last(t); s.Nearby == nil || s.Nearby.At == read {
		t.Errorf("%+v", s.Nearby)
	}
}

// A poll of the site does not cut short the time the harpoon has.
func TestAPollDoesNotCancelTheWaitAfterAPickUp(t *testing.T) {
	r := newLootRig(t)
	r.wait()
	r.wait()
	reads := r.factory.count("list_nearby")
	r.byPilot(pilot, "take", ballOf(chunk))
	r.clock.advance(300 * time.Millisecond)
	r.loop.polled()
	r.tick()
	if n := r.factory.count("list_nearby"); n != reads {
		t.Errorf("read %v after the pick-up", 300*time.Millisecond)
	}
	if d := r.wait(); d != settleFor-300*time.Millisecond || r.factory.count("list_nearby") != reads+1 {
		t.Errorf("after %v: %d readings", d, r.factory.count("list_nearby")-reads)
	}
}

// A bridge without --loot says that it knows pick-up, and stops saying it to a
// site that has gone back to a version that refuses the field.
func TestASiteThatRefusesTheFlagGetsTheRest(t *testing.T) {
	r := newLootRig(t, func(r *prodRig) { r.gate.Loot = false })
	r.wait()
	r.wait()
	if s := r.site.last(t); told(s) != "false" {
		t.Fatalf("%q", told(s))
	}
	r.harness.site.refuse = func(s site.Snapshot) error {
		if s.Bridge.Loot != nil {
			return &site.APIError{Status: 400}
		}
		return nil
	}
	posts := r.harness.site.count()
	for range 8 {
		r.wait()
	}
	if n := r.harness.site.count() - posts; n != 7 {
		t.Errorf("%d snapshots of 8 were taken", n)
	}
}

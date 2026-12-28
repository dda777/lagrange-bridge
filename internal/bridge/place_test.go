package bridge

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/dda777/lagrange-bridge/internal/site"
)

// shipAt is a get_ship_state reply with the ship x metres along one axis.
func shipAt(system int, x float64) string {
	return fmt.Sprintf(`{"ship_name":"Test Forge","type_name":"Creation","in_space":true,"berthed":false,"solar_system_id":%d,"position":[%f,777123456.5,-9.25],"speed":0.0,"mode_name":"manual"}`, system, x)
}

func newPlaceRig(t *testing.T) *prodRig {
	r := newLootRig(t, func(r *prodRig) {
		r.harness.site.takesPlace = true
		r.factory.ships = shipAt(31, 555000111)
	})
	r.nextList()
	r.nextList()
	return r
}

// nextList goes on until there is a new list, and gives the number of its place, or 0.
func (r *prodRig) nextList() int64 {
	r.t.Helper()
	for reads := r.factory.count("list_nearby"); r.factory.count("list_nearby") == reads; {
		r.wait()
	}
	return placeOf(r.site.last(r.t))
}

func placeOf(s site.Snapshot) int64 {
	if s.Nearby == nil || s.Nearby.Place == nil {
		return 0
	}
	return *s.Nearby.Place
}

func TestThePlaceStaysWhileTheShipDoes(t *testing.T) {
	r := newPlaceRig(t)
	first := r.nextList()
	if first == 0 {
		t.Fatal("no place")
	}
	for _, x := range []float64{555000111, 555000400, 555001500, 554999000} {
		r.factory.ships = shipAt(31, x)
		if got := r.nextList(); got != first {
			t.Errorf("at %f: place %d, not %d", x, got, first)
		}
	}
	// A list that did not change has the number too, and so has one after a pick-up.
	if s := r.site.last(t); !s.Nearby.Same {
		t.Errorf("%+v", s.Nearby)
	}
	r.byPilot(pilot, "take", ballOf(chunk))
	r.factory.nearby = `{"objects":[],"truncated":false}`
	if got := r.nextList(); got != first {
		t.Errorf("after a pick-up: %d", got)
	}
}

// The pilot presses the button and warps, jumps or casts away before the next list.
func TestALeftPlaceIsNeverTheSame(t *testing.T) {
	for name, there := range map[string]string{
		"a warp": shipAt(31, 9e9), "another system": shipAt(32, 555000111), "a flight": shipAt(31, 555004000),
	} {
		r := newPlaceRig(t)
		first := r.nextList()
		r.factory.ships, r.factory.nearby = there, `{"objects":[],"truncated":false}`
		seen := map[int64]bool{}
		for range 4 {
			seen[r.nextList()] = true
		}
		delete(seen, 0) // On the way.
		if len(seen) != 1 || seen[first] {
			t.Errorf("%s: %v after %d", name, seen, first)
		}
		// Back again it is another place: what happened meanwhile is not known.
		r.factory.ships = shipAt(31, 555000111)
		r.nextList()
		if got := r.nextList(); got == first || got == 0 {
			t.Errorf("%s: %d when back", name, got)
		}
	}
}

// The ship leaves between the list and the reading of the ship, or just before the list.
func TestAShipThatLeavesDuringTheReadingsHasNoPlace(t *testing.T) {
	for _, during := range []string{"list_nearby", "get_dock_status"} {
		r := newPlaceRig(t)
		first := r.nextList()
		r.factory.hold = func(command string) {
			if command == during {
				r.factory.ships = shipAt(31, 9e9)
			}
		}
		for range 2 {
			if got := r.nextList(); during == "list_nearby" && got == first {
				t.Errorf("%s: the list has the place left behind", during)
			}
		}
		r.factory.hold = nil
		if got := r.nextList(); got == first || got == 0 {
			t.Errorf("%s: %d", during, got)
		}
	}
}

func TestWithoutAPositionThereIsNoPlace(t *testing.T) {
	r := newPlaceRig(t)
	first := r.nextList()
	for _, ship := range []string{
		`{"in_space":true,"solar_system_id":31}`, `{"in_space":true,"solar_system_id":31,"position":[1,2]}`, `{"in_space":true,"position":[1,2,3]}`,
		`{"in_space":false,"solar_system_id":31,"position":[1,2,3]}`, `{"data":{"code":"game_error","detail":{"reason":"disconnected"}}}`, `{"in_space":"yes"}`,
	} {
		r.factory.ships = ship
		r.wait()
		for range 2 {
			if got := r.nextList(); got != 0 {
				t.Errorf("%s: %d", ship, got)
			}
		}
	}
	r.factory.ships = shipAt(31, 555000111)
	r.nextList()
	if got := r.nextList(); got != first { // The same spot: nothing was in between but silence.
		t.Errorf("%d, not %d", got, first)
	}
	// An object may be missing only because the game lists a hundred.
	r.factory.nearby = `{"objects":[],"truncated":true}`
	if got := r.nextList(); got != 0 {
		t.Errorf("%d for a list that was cut", got)
	}
}

// A restarted bridge must not repeat a number the site knows for another place.
func TestARestartedBridgeRepeatsNoNumber(t *testing.T) {
	r := newPlaceRig(t)
	first := r.nextList()
	r.loop.around = around{}
	r.nextList()
	r.nextList()
	if got := r.nextList(); got <= first {
		t.Errorf("%d after %d", got, first)
	}
}

func TestASiteWithoutPlacesCostsNothing(t *testing.T) {
	r := newLootRig(t)
	for range 9 { // 2 minutes
		r.wait()
	}
	ships, cargo := r.factory.count("get_ship_state"), r.factory.count("list_cargo")
	if s := r.site.last(t); s.Nearby.Place != nil || ships != cargo {
		t.Errorf("%+v, %d readings of the ship and %d of the cargo", s.Nearby, ships, cargo)
	}
}

func TestASiteThatRefusesThePlaceKeepsTheList(t *testing.T) {
	r := newPlaceRig(t)
	r.harness.site.takesPlace = false
	r.harness.site.refuse = func(s site.Snapshot) error {
		if placeOf(s) != 0 {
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

func TestThePositionIsNotSent(t *testing.T) {
	r := newPlaceRig(t)
	r.factory.ships = shipAt(30009999, 555000111)
	for range 4 {
		r.nextList()
	}
	if placeOf(r.site.last(t)) == 0 {
		t.Fatal("no place")
	}
	r.harness.site.mu.Lock()
	defer r.harness.site.mu.Unlock()
	sent, _ := json.Marshal(r.harness.site.posts)
	for _, secret := range []string{"555000111", "5.55000111", "777123456", "9.25", "30009999", "position", "system"} {
		if strings.Contains(string(sent), secret) {
			t.Errorf("%q is sent", secret)
		}
	}
}

package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// noRoom is the refusal of the game: free is the sum over all containers.
func noRoom(required, free float64) answer {
	return answer{raw: gameError("refused", fmt.Sprintf(`,"game_reason":"DigitalChemistryJobError_DestinationFull","game_values":{"free":%v,"required":%v}`, free, required))}
}

// bins is a reply to list_cargo with these containers, and quantities of type 5.
func bins(quantity float64, free ...float64) string {
	rows := []string{`{"name":"Box","dedicated":true,"capacity":6.0,"used":1.0,"free":5.0}`}
	for _, f := range free {
		rows = append(rows, fmt.Sprintf(`{"name":"Box","dedicated":false,"capacity":350.0,"used":%v,"free":%v}`, 350-f, f))
	}
	return fmt.Sprintf(`{"containers":[%s],"items":[{"item_id":1,"type_id":5,"quantity":%v}]}`, strings.Join(rows, ","), quantity)
}

// full is a rig whose finished job was refused once, with that hold.
func full(t *testing.T, required float64, cargo string) *rig {
	r := newRig(t, step7(5))
	r.game.cargo = cargo
	r.tick()
	r.game.finish("1")
	r.game.needs = required
	r.after(TAct)
	r.wantCalls("collect_output", 1)
	return r
}

// emptied is a job refused with 20 m3 free, while the pilot empties the hold before the
// first reading after that succeeds.
func emptied(t *testing.T, readings ...answer) *rig {
	r := newRig(t, step7(5))
	r.game.cargo = bins(10, 20)
	r.tick()
	r.game.finish("1")
	r.game.on("list_cargo", readings...)
	refusal := noRoom(128, 20)
	refusal.then = func() { r.game.cargo = bins(0, 349) }
	r.game.on("collect_output", refusal)
	r.after(TAct)
	r.wantCalls("collect_output", 1)
	return r
}

func TestRoomMadeBeforeTheFirstReadingCounts(t *testing.T) {
	for name, readings := range map[string][]answer{
		"while the collect was under way": nil,
		"while the cargo gave no answer":  {{err: gpKilled}, {err: gpKilled}},
	} {
		for _, restart := range []bool{false, true} {
			r := emptied(t, readings...)
			if restart {
				r.restart()
			}
			r.run(5 * time.Minute)
			if got := len(r.kinds(Collected)); got != 1 {
				t.Errorf("%s, restart %v: collected %d times", name, restart, got)
			}
		}
	}
}

// If the game and its list of the cargo count differently, the difference is not room.
func TestAnotherWayToCountIsNotRoom(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.cargo = bins(10, 200)
	r.tick()
	r.game.finish("1")
	for range 1000 {
		r.game.on("collect_output", noRoom(384, 100))
	}
	r.run(29 * time.Minute)
	if n := len(r.game.all("collect_output")); n > 1+maxApart {
		t.Errorf("%d collects", n)
	}
	r.wantKind(CargoFull, 1)
	r.run(5 * time.Hour)
	if n := len(r.game.all("collect_output")); n > 1+maxApart+10 {
		t.Errorf("%d collects in 5 hours", n)
	}
}

// Whatever keeps the engine from seeing the room, it tries again after a while.
func TestALongWaitTriesOnceMore(t *testing.T) {
	r := full(t, 384, bins(10, 340))
	r.game.needs = 0 // The next one fits, and no reading shows why.
	r.run(TRoomRetry - time.Minute)
	r.wantKind(Collected, 0)
	r.run(3 * time.Minute)
	r.wantKind(Collected, 1)

	r = full(t, 384, bins(10, 340))
	for range 1000 {
		r.game.on("list_cargo", answer{err: errDown})
	}
	r.run(2 * time.Hour)
	r.wantCalls("collect_output", 1) // Not without a reading.
}

func TestTheTextNamesWhatThePilotCanDo(t *testing.T) {
	d := full(t, 384, bins(10, 340)).wantKind(CargoFull, 1)[0]
	if text := strings.ToLower(d.Text); !strings.Contains(text, "as soon as there is room") || !strings.Contains(text, "collect") || strings.Contains(text, "continue") || len(d.Text) > 200 {
		t.Errorf("%s", d.Text)
	}
}

// The live case: one unit bigger than any container of the ship, tried every minute.
func TestAHopelessCollectIsNotRepeated(t *testing.T) {
	r := full(t, 384, bins(10, 340, 30, 7))
	r.run(12 * time.Hour)
	// The first one, and the late tries: never sooner than after 30 minutes.
	calls := r.game.all("collect_output")
	if len(calls) < 23 || len(calls) > 24 {
		t.Errorf("%d collects in 12 hours", len(calls))
	}
	for i := range calls[1:] {
		if d := calls[i+1].at.Sub(calls[i].at); d < TRoomRetry {
			t.Errorf("again after %v", d)
		}
	}
	d := r.wantKind(CargoFull, len(calls))[0]
	if d.Reason != ReasonNoRoom || d.ModuleID != "1" || d.RecipeID != "7" || !strings.Contains(d.Text, "384") {
		t.Errorf("%+v", d)
	}
	r.wantKind(Stuck, 0) // Not overdue either: it is known why it waits.
	r.wantKind(Errors, 0)
	if n := len(r.game.all("list_cargo")); n > 12*60+30 {
		t.Errorf("%d readings of the cargo in 12 hours", n)
	}
}

func TestEachChangeOfTheHoldIsWorthOneCollect(t *testing.T) {
	for name, c := range map[string]struct {
		required float64
		before   string
		after    string
		again    bool
	}{
		"more room in a container":      {384, bins(10, 340, 30), bins(9, 340, 38), true},
		"in one, less in another":       {384, bins(10, 340, 30), bins(10, 300, 70), true},
		"another container":             {384, bins(10, 340), bins(10, 340, 350), true},
		"less room":                     {384, bins(10, 340, 30), bins(12, 330, 30), false},
		"other goods, the same room":    {384, bins(10, 340, 30), bins(12, 340, 30), false},
		"the order of the containers":   {384, bins(10, 340, 30), bins(10, 30, 340), false},
		"what the ship uses up":         {384, bins(10, 340, 30), bins(9.9, 340.04, 30), false},
		"a little, and it was all":      {40, bins(10, 25, 14.9), bins(9, 25, 15.1), true},
		"a little, in one container":    {40, bins(10, 39.9, 20), bins(9, 40, 20), true},
		"a small product":               {0.1, bins(10, 0.04), bins(9, 0.1), true},
		"no word on the room":           {384, bins(10), bins(9), true},
		"nothing changed, and no word":  {384, bins(10), bins(10), false},
		"the room is not told any more": {384, bins(10, 30), `{"items":[{"type_id":5,"quantity":10}],"containers":[{}]}`, false},
	} {
		r := full(t, c.required, c.before)
		r.run(5 * time.Minute)
		r.wantCalls("collect_output", 1)
		r.game.cargo = c.after
		r.run(15 * time.Minute)
		want := 1
		if c.again {
			want = 2
		}
		if n := len(r.game.all("collect_output")); n != want {
			t.Errorf("%s: %d collects, want %d", name, n, want)
		}
		r.wantKind(CargoFull, 1) // Once, however many tries.
	}
}

// Small steps add up: the comparison is with the hold at the refusal.
func TestRoomThatGrowsSlowlyAddsUp(t *testing.T) {
	r := full(t, 384, bins(100, 30))
	for i := range 28 { // 0.04 m3 a minute, as seen live.
		r.game.cargo = bins(100-float64(i), 30+0.04*float64(i+1))
		r.run(time.Minute)
	}
	if n := len(r.game.all("collect_output")); n != 3 {
		t.Errorf("%d collects while 1.1 m3 came free", n)
	}
}

func TestRoomLetsTheCollectThrough(t *testing.T) {
	r := full(t, 128, bins(10, 100))
	r.run(20 * time.Minute)
	r.wantKind(Collected, 0)
	r.game.cargo, r.game.needs = bins(5, 200), 0
	r.run(TRecheck + 2*Tick)
	r.wantKind(Collected, 1)
	if len(r.noRoom) != 0 {
		t.Errorf("%+v", r.noRoom)
	}
}

func TestContinueRetriesACollectAndTellsAnew(t *testing.T) {
	r := full(t, 384, bins(10, 340))
	r.run(10 * time.Minute)
	r.control.Resume++
	r.run(10 * time.Minute)
	r.wantCalls("collect_output", 2)
	r.wantKind(CargoFull, 2)
	// Neither a pause nor another goal is a word about the hold.
	r.control.State = StatePaused
	r.run(time.Minute)
	r.control.State, r.control.Goal = StateRunning, "new"
	r.run(10 * time.Minute)
	r.wantCalls("collect_output", 2)
}

func TestTheWaitForRoomSurvivesARestart(t *testing.T) {
	r := full(t, 384, bins(10, 340))
	for range 5 {
		r.restart()
		r.run(5 * time.Minute)
	}
	r.wantCalls("collect_output", 1)
	r.wantKind(CargoFull, 1)
	r.game.cargo = bins(5, 349)
	r.run(10 * time.Minute)
	r.wantCalls("collect_output", 2)
}

// Without a goal the engine asks for no plan, so it looks at the hold itself.
func TestRoomIsSeenWithoutAGoal(t *testing.T) {
	r := full(t, 128, bins(10, 100))
	r.control.Goal = ""
	r.game.cargo = bins(5, 200)
	r.run(TRecheck + 2*Tick)
	r.wantCalls("collect_output", 2)
}

// Another job in the module has nothing to do with the last one.
func TestTheWaitEndsWithTheJob(t *testing.T) {
	r := full(t, 384, bins(10, 340))
	r.game.module("1").job = "" // The pilot collected it by hand.
	r.planner.plan.Steps = nil
	r.run(time.Minute)
	if len(r.noRoom) != 0 || len(r.Snapshot().NoRoom) != 0 {
		t.Errorf("%+v", r.noRoom)
	}
}

// The other modules go on, and a cargo that cannot be read does not hold them up.
func TestAFullHoldStopsOnlyItsModule(t *testing.T) {
	r := full(t, 384, bins(10, 340))
	r.game.add("2")
	r.planner.plan.Steps = []Step{on("2", 5)}
	for range 100 {
		r.game.on("list_cargo", answer{err: errDown})
	}
	r.control.Resume++ // Asks for a plan.
	r.run(time.Minute)
	r.game.script["list_cargo"] = nil
	r.run(30 * time.Minute)
	if n := len(r.game.all("start_job")); n < 2 {
		t.Errorf("%d starts", n)
	}
}

func TestStateKeepsTheWaitForRoom(t *testing.T) {
	r := full(t, 384, bins(10, 340, 7))
	text, err := json.Marshal(r.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var s State
	if err := json.Unmarshal(text, &s); err != nil {
		t.Fatal(err)
	}
	n := s.NoRoom["1"]
	if !n.Known || n.Again || n.Required != 384 || len(n.Free) != 2 || n.Free[0] != 340 || n.JobID == "" {
		t.Errorf("%+v", n)
	}
}
